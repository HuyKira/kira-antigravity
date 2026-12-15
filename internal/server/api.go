package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"kira-antigravity/internal/antigravity"
	"kira-antigravity/internal/config"
	"kira-antigravity/internal/protocol"
	"kira-antigravity/internal/version"
)

// protectAdminAPI blocks DNS rebinding (Host check), cross-site browser requests
// (Origin + Sec-Fetch-Site + Content-Type checks), while permitting same-origin
// Web UI calls and non-browser loopback CLI/MCP clients.
func (s *Server) protectAdminAPI(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isAllowedLoopbackHost(r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "non-loopback Host header blocked for security",
			})
			return
		}
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if ok, reason := browserRequestAllowed(r); !ok {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": reason})
			return
		}
		// Echo ACAO only for the same-origin Origin; non-browser and
		// vscode-file/webview Origins get no CORS headers.
		if isSameOrigin(origin, r) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
		}
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
			hasBody := r.ContentLength != 0 || len(r.TransferEncoding) > 0
			ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
			if (hasBody || ct != "") && !strings.HasPrefix(ct, "application/json") {
				writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{
					"error": "Content-Type must be application/json",
				})
				return
			}
		}
		next(w, r)
	}
}

func isAllowedLoopbackHost(hostHeader string) bool {
	raw := strings.TrimSpace(hostHeader)
	if raw == "" {
		return false
	}
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	} else if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]")
	}
	return isLoopbackHostname(host)
}

func (s *Server) handleOverview(w http.ResponseWriter, _ *http.Request) {
	cfg := s.store.Get()
	providerIDs := make([]string, 0, len(cfg.Providers))
	type modelBadge struct {
		Ref           string   `json:"ref"`
		Alias         string   `json:"alias"`
		Name          string   `json:"name"`
		ProviderID    string   `json:"providerId"`
		ProviderName  string   `json:"providerName"`
		Enabled       bool     `json:"enabled"`
		Hidden        bool     `json:"hidden,omitempty"`
		Inputs        []string `json:"inputs"`
		Reasoning     bool     `json:"reasoning"`
		SupportsTools bool     `json:"supportsTools"`
		ContextWindow int      `json:"contextWindow"`
		MaxTokens     int      `json:"maxTokens"`
		Tags          []string `json:"tags"`
	}
	models := make([]modelBadge, 0)
	for _, p := range cfg.Providers {
		providerIDs = append(providerIDs, p.ID)
		for _, m := range p.Models {
			models = append(models, modelBadge{
				Ref:           p.ID + "/" + m.ID,
				Alias:         m.Alias,
				Name:          m.Name,
				ProviderID:    p.ID,
				ProviderName:  p.Name,
				Enabled:       p.Enabled && m.Enabled,
				Hidden:        m.Hidden,
				Inputs:        m.Inputs,
				Reasoning:     m.Reasoning,
				SupportsTools: m.SupportsTools,
				ContextWindow: m.ContextWindow,
				MaxTokens:     m.MaxTokens,
				Tags:          m.Tags,
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"version":            version.Version,
		"os":                 runtime.GOOS,
		"cloudCodeConnected": s.cloudCode.hasSeenCloudCode(),
		"uptimeSec":          int64(time.Since(s.startedAt).Seconds()),
		"endpoint":           antigravity.EndpointBase(cfg),
		"configPath":         s.store.Path(),
		"inFlight":           s.guard.InFlight(),
		"health":             s.guard.Snapshot(providerIDs),
		"models":             models,
		"routing":            cfg.Routing,
		"guardrails":         cfg.Guardrails,
		"antigravity":        antigravity.GetSyncStatus(cfg),
		"summary":            s.telemetry.Summary(60),
		"update":             s.updateInfo(),
	})
}

// updateInfo returns the cached update information without any network I/O.
func (s *Server) updateInfo() version.UpdateInfo {
	if s.updateChecker == nil {
		return version.UpdateInfo{CurrentVersion: version.Version}
	}
	return s.updateChecker.Cached()
}

// handleUpdateCheck triggers an on-demand update check and returns the result.
// The request never blocks the gateway for long: the checker has its own
// timeout and fails open when GitHub is unreachable.
func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.CheckForUpdate(ctx))
}

func (s *Server) recordUpdateOutcome(at time.Time, errMsg string, res *version.ApplyResult) {
	s.updateStateMu.Lock()
	s.lastUpdateAttemptAt = at
	s.lastUpdateError = errMsg
	if res != nil {
		cp := *res
		s.lastUpdateResult = &cp
	} else {
		s.lastUpdateResult = nil
	}
	s.updateStateMu.Unlock()
}

// handleUpdateStatus reports current version, build metadata, cached update
// status, update configuration, and last apply state without network I/O.
func (s *Server) handleUpdateStatus(w http.ResponseWriter, _ *http.Request) {
	cfg := s.store.Get()

	s.updateStateMu.Lock()
	attemptAt := s.lastUpdateAttemptAt
	lastErr := s.lastUpdateError
	var lastRes *version.ApplyResult
	if s.lastUpdateResult != nil {
		cp := *s.lastUpdateResult
		lastRes = &cp
	}
	s.updateStateMu.Unlock()

	payload := map[string]any{
		"ok":             true,
		"currentVersion": version.Version,
		"build":          version.CurrentBuildInfo(),
		"update":         s.updateInfo(),
		"config":         cfg.Update,
		"officialRepo":   version.DefaultUpdateRepo,
		"inProgress":     s.updateInFlight.Load(),
		"lastError":      lastErr,
		"lastResult":     lastRes,
	}
	if !attemptAt.IsZero() {
		payload["lastAttemptAt"] = attemptAt.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleUpdateApply stages a verified release from the compiled official repo
// and spawns the detached _finish-update helper to complete installation.
func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	const maxUpdateApplyBodyBytes = 64 << 10
	body, err := io.ReadAll(io.LimitReader(r.Body, maxUpdateApplyBodyBytes+1))
	if err != nil || len(body) > maxUpdateApplyBodyBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid or oversized update request"})
		return
	}

	var req struct {
		Force bool `json:"force"`
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 {
		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &rawMap); err != nil || rawMap == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "request body must be a JSON object"})
			return
		}
		for k := range rawMap {
			if strings.EqualFold(k, "repository") || strings.EqualFold(k, "repo") {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"ok":    false,
					"error": "repository override is not permitted over HTTP; use CLI --repo",
				})
				return
			}
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body: " + err.Error()})
			return
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body: trailing data"})
			return
		}
	}

	if !s.updateInFlight.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "an update is already in progress"})
		return
	}
	defer s.updateInFlight.Store(false)

	targetExe, exeErr := os.Executable()
	if exeErr == nil {
		if abs, absErr := filepath.Abs(targetExe); absErr == nil {
			targetExe = abs
		}
		if resolved, symErr := filepath.EvalSymlinks(targetExe); symErr == nil {
			targetExe = resolved
		}
	}

	s.updateStateMu.Lock()
	stageFn := s.stageUpdateFn
	launchFn := s.launchFinishUpdateFn
	serviceInstalledFn := s.serviceInstalledFn
	shutdownFn := s.shutdownFn
	s.updateStateMu.Unlock()

	if stageFn == nil {
		stageFn = version.StageRelease
	}
	if launchFn == nil {
		launchFn = version.StartDetached
	}
	if serviceInstalledFn == nil {
		serviceInstalledFn = antigravity.ServiceInstalled
	}

	stageCtx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()

	result, err := stageFn(stageCtx, version.ApplyOptions{
		Repo:           version.DefaultUpdateRepo,
		CurrentVersion: version.Version,
		TargetBinary:   targetExe,
		Force:          req.Force,
	})
	attemptAt := time.Now().UTC()
	if err != nil {
		s.recordUpdateOutcome(attemptAt, err.Error(), nil)
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	if result.UpToDate && !req.Force {
		s.recordUpdateOutcome(attemptAt, "", &result)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"upToDate": true,
			"result":   result,
		})
		return
	}

	targetBinary := strings.TrimSpace(result.BinaryPath)
	if targetBinary == "" {
		targetBinary = targetExe
	}
	if strings.TrimSpace(result.StagedPath) == "" || targetBinary == "" {
		errMsg := "staged binary path or target binary path is empty"
		s.recordUpdateOutcome(attemptAt, errMsg, &result)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": errMsg})
		return
	}

	cfg := s.store.Get()
	serviceInstalled := serviceInstalledFn()
	helperArgs := []string{
		"_finish-update",
		"--staged", result.StagedPath,
		"--target", targetBinary,
		"--pid", strconv.Itoa(os.Getpid()),
	}
	if cfgPath := strings.TrimSpace(s.store.Path()); cfgPath != "" {
		helperArgs = append(helperArgs, "--config", cfgPath)
	}
	if runtime.GOOS != "windows" {
		// Give the gateway a brief window to flush its 200 OK response before
		// systemd/launchctl restarts the service process.
		helperArgs = append(helperArgs, "--delay-ms", "350")
	}
	if antigravity.GetSyncStatus(cfg).Active() {
		helperArgs = append(helperArgs, "--sync")
	}
	if serviceInstalled {
		helperArgs = append(helperArgs, "--restart")
	}

	helperExe := targetExe
	if runtime.GOOS == "windows" {
		// On Windows, run the staged binary itself so the running target
		// executable unlocks once this gateway process exits.
		helperExe = result.StagedPath
	}
	if helperExe == "" {
		helperExe = result.StagedPath
	}
	if err := launchFn(helperExe, helperArgs); err != nil {
		s.recordUpdateOutcome(attemptAt, err.Error(), &result)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": "failed to launch update helper: " + err.Error(),
		})
		return
	}

	result.NeedsRestart = true
	s.recordUpdateOutcome(attemptAt, "", &result)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"applying":         true,
		"currentVersion":   result.CurrentVersion,
		"targetVersion":    result.TargetVersion,
		"releaseUrl":       result.ReleaseURL,
		"restartScheduled": serviceInstalled,
	})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if runtime.GOOS == "windows" && shutdownFn != nil {
		go shutdownFn()
	}
}

func (s *Server) handleGetConfig(w http.ResponseWriter, _ *http.Request) {
	// SecretString.MarshalJSON automatically masks all API keys!
	cfg := s.store.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"config":     cfg,
		"configPath": s.store.Path(),
		"endpoint":   antigravity.EndpointBase(cfg),
	})
}

func (s *Server) handleExportConfig(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	data, err := s.store.ExportRedactedConfig(format)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var payload any = json.RawMessage(data)
	if format == "base64" {
		payload = string(data)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": payload})
}

func (s *Server) handleImportConfig(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(io.LimitReader(r.Body, (2<<20)+1))
	if err != nil || len(data) > 2<<20 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid or oversized config import"})
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "config import must be a JSON object"})
		return
	}
	mode := r.URL.Query().Get("mode")
	syncParam := strings.TrimSpace(r.URL.Query().Get("sync"))
	syncRequested := syncParam == "1" || strings.EqualFold(syncParam, "true")
	if raw, wrapped := fields["data"]; wrapped {
		if value, ok := fields["mode"]; ok && json.Unmarshal(value, &mode) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid import mode"})
			return
		}
		if value, ok := fields["sync"]; ok && json.Unmarshal(value, &syncRequested) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid sync flag"})
			return
		}
		data = raw
	}
	updated, err := s.store.ImportConfig(data, mode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.guard.UpdateConfig(updated.Guardrails)
	result := map[string]any{"ok": true, "config": updated}
	if syncRequested {
		status, syncErr := antigravity.ApplySync(updated)
		result["synced"] = syncErr == nil
		if syncErr != nil {
			result["syncError"] = syncErr.Error()
		} else {
			result["antigravity"] = status
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var incoming config.Config
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&incoming); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	updated, err := s.store.UpdateFromAPI(incoming)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.guard.UpdateConfig(updated.Guardrails)

	syncParam := strings.TrimSpace(r.URL.Query().Get("sync"))
	if syncParam == "1" || strings.EqualFold(syncParam, "true") {
		st, serr := antigravity.ApplySync(updated)
		if serr != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":              true,
				"config":          updated,
				"synced":          false,
				"settingsChanged": false,
				"syncError":       serr.Error(),
				"antigravity":     antigravity.GetSyncStatus(updated),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"config":          updated,
			"synced":          true,
			"settingsChanged": st.SettingsChanged,
			"antigravity":     st,
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"config":      updated,
		"antigravity": antigravity.GetSyncStatus(updated),
	})
}

// handleReloadConfig re-reads config.json from disk into the running store and
// guard so external writers (CLI config mutators, hand edits) take effect
// without a restart and without the next Studio Save clobbering them.
func (s *Server) handleReloadConfig(w http.ResponseWriter, _ *http.Request) {
	updated, err := s.store.Reload()
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.guard.UpdateConfig(updated.Guardrails)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"configPath": s.store.Path(),
		"config":     updated,
	})
}

type providerActionReq struct {
	ProviderID    string            `json:"providerId"`
	ModelID       string            `json:"modelId"`
	BaseURL       string            `json:"baseUrl"`
	API           string            `json:"api"`
	AuthType      string            `json:"auth"`
	APIKey        string            `json:"apiKey"`
	AccountID     string            `json:"accountId"`
	CustomHeaders map[string]string `json:"customHeaders"`
}

func resolveActionProvider(cfg config.Config, req providerActionReq) (config.ProviderConfig, string, error) {
	var saved *config.ProviderConfig
	for i := range cfg.Providers {
		if cfg.Providers[i].ID == req.ProviderID {
			saved = &cfg.Providers[i]
			break
		}
	}

	// Saved-only lookup (e.g. CLI `doctor` or Overview probe button)
	if strings.TrimSpace(req.BaseURL) == "" {
		if saved == nil {
			return config.ProviderConfig{}, "", errors.New("provider not found")
		}
		modelID := strings.TrimSpace(req.ModelID)
		if modelID == "" && len(saved.Models) > 0 {
			modelID = saved.Models[0].ID
		}
		out := *saved
		expandedURL, err := config.ExpandProviderURL(out.BaseURL, out.AccountID)
		if err != nil {
			return config.ProviderConfig{}, "", err
		}
		out.BaseURL = expandedURL
		if err := config.ValidateUpstreamURL(out.BaseURL, cfg.Server.AllowInsecureLAN); err != nil {
			return config.ProviderConfig{}, "", err
		}
		return out, modelID, nil
	}

	api := config.NormalizeAPIType(req.API)
	if api == "" {
		api = "openai-compatible"
	}
	authType := strings.TrimSpace(req.AuthType)
	if authType == "" {
		authType = "bearer"
	}
	baseURL := strings.TrimSpace(req.BaseURL)
	hdrs := make(map[string]string, len(req.CustomHeaders))
	for hk, hv := range req.CustomHeaders {
		if strings.TrimSpace(hk) != "" {
			hdrs[hk] = hv
		}
	}

	accountID := strings.TrimSpace(req.AccountID)
	if accountID == "" && saved != nil {
		accountID = saved.AccountID
	}

	prov := config.ProviderConfig{
		ID:            req.ProviderID,
		BaseURL:       baseURL,
		API:           api,
		AuthType:      authType,
		APIKey:        config.NewSecret(req.APIKey),
		AccountID:     accountID,
		CustomHeaders: hdrs,
	}
	if err := config.ResolveProviderCredentials(&prov, saved, true); err != nil {
		return config.ProviderConfig{}, "", err
	}
	expandedURL, err := config.ExpandProviderURL(prov.BaseURL, prov.AccountID)
	if err != nil {
		return config.ProviderConfig{}, "", err
	}
	prov.BaseURL = expandedURL
	// Probe/test actions carry no Models field; keep the saved models so
	// reasoning probes (probeReasoning) also work for unsaved UI edits.
	if saved != nil {
		prov.Models = append([]config.ModelConfig(nil), saved.Models...)
	}
	if err := config.ValidateUpstreamURL(prov.BaseURL, cfg.Server.AllowInsecureLAN); err != nil {
		return config.ProviderConfig{}, "", err
	}
	modelID := strings.TrimSpace(req.ModelID)
	if modelID == "" && saved != nil && len(saved.Models) > 0 {
		modelID = saved.Models[0].ID
	}
	return prov, modelID, nil
}

func buildModelsListURL(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	switch {
	case strings.HasSuffix(b, "/chat/completions"):
		return strings.TrimSuffix(b, "/chat/completions") + "/models"
	case strings.HasSuffix(b, "/responses"):
		return strings.TrimSuffix(b, "/responses") + "/models"
	case strings.HasSuffix(b, "/v1/messages"):
		return strings.TrimSuffix(b, "/messages") + "/models"
	case hasVersionedOrOpenAISuffix(b):
		return b + "/models"
	default:
		return b + "/v1/models"
	}
}

func (s *Server) noRedirectClient() http.Client {
	c := *s.httpClient
	c.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return errors.New("redirects are disabled for provider connectivity checks")
	}
	return c
}

func (s *Server) handleDiscoverModels(w http.ResponseWriter, r *http.Request) {
	var req providerActionReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	cfg := s.store.Get()
	prov, _, err := resolveActionProvider(cfg, req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()

	endpoint, models, err := s.discoverProviderModels(ctx, cfg, prov)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": redactProviderSecrets(err.Error(), prov)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "endpoint": endpoint, "models": models})
}

type discoveredModel struct {
	ID            string                     `json:"id"`
	Name          string                     `json:"name"`
	Reasoning     *bool                      `json:"reasoning,omitempty"`
	ContextWindow int                        `json:"contextWindow,omitempty"`
	MaxTokens     int                        `json:"maxTokens,omitempty"`
	Inputs        []string                   `json:"inputs,omitempty"`
	Pricing       *config.ModelPricingConfig `json:"pricing,omitempty"`
}

func discoveryKind(prov config.ProviderConfig, u *url.URL) string {
	identity := strings.ToLower(prov.ID + " " + u.Hostname())
	switch {
	case strings.Contains(identity, "workers-ai") || strings.Contains(identity, "cloudflare") && strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/ai/v1"):
		return "workers-ai"
	case strings.Contains(identity, "dashscope"):
		return "dashscope"
	case strings.Contains(identity, "fireworks"):
		return "fireworks"
	case strings.Contains(identity, "siliconflow"):
		return "siliconflow"
	case strings.Contains(identity, "openrouter"):
		return "openrouter"
	default:
		return "generic"
	}
}

func discoveryURL(prov config.ProviderConfig) (*url.URL, string, error) {
	u, err := url.Parse(prov.BaseURL)
	if err != nil {
		return nil, "", errors.New("invalid provider URL")
	}
	kind := discoveryKind(prov, u)
	query := u.Query()
	u.RawQuery, u.Fragment = "", ""
	if kind == "workers-ai" && strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/ai/v1") {
		u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1") + "/models/search"
	} else {
		u, err = url.Parse(buildModelsListURL(u.String()))
		if err != nil {
			return nil, "", errors.New("invalid model discovery URL")
		}
	}
	switch kind {
	case "workers-ai":
		query.Set("page", "1")
		query.Set("per_page", "100")
	case "dashscope":
		query.Set("page_no", "1")
		query.Set("page_size", "100")
	case "siliconflow":
		query.Set("sub_type", "chat")
	}
	u.RawQuery = query.Encode()
	return u, kind, nil
}

func validateDiscoveryURL(raw, origin string, allowLAN bool) error {
	if !config.SameBaseURLOrigin(raw, origin) {
		return errors.New("model discovery pagination must remain on the provider origin")
	}
	if err := config.ValidateUpstreamURL(raw, allowLAN); err != nil {
		return errors.New("unsafe model discovery URL")
	}
	return nil
}

// discoverProviderModels bounds each response and never follows redirects or
// pagination links outside the configured provider origin.
func (s *Server) discoverProviderModels(ctx context.Context, cfg config.Config, prov config.ProviderConfig) (string, []discoveredModel, error) {
	if expandedURL, err := config.ExpandProviderURL(prov.BaseURL, prov.AccountID); err != nil {
		return "", nil, err
	} else {
		prov.BaseURL = expandedURL
	}
	isGoogleAI := strings.Contains(strings.ToLower(prov.BaseURL), "generativelanguage.googleapis.com")
	u, kind, err := discoveryURL(prov)
	if err != nil {
		return "", nil, err
	}
	endpoint := u.String()
	seenModels, visited, seenTokens := map[string]bool{}, map[string]bool{}, map[string]bool{}
	models := make([]discoveredModel, 0)
	client := s.noRedirectClient()
	for page := 1; page <= 10; page++ {
		current := u.String()
		if err := validateDiscoveryURL(current, prov.BaseURL, cfg.Server.AllowInsecureLAN); err != nil {
			return endpoint, nil, err
		}
		if visited[current] {
			break
		}
		visited[current] = true
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, current, nil)
		if err != nil {
			return endpoint, nil, errors.New("invalid model discovery request")
		}
		applyProviderAuth(req, prov)
		resp, err := client.Do(req)
		if err != nil {
			return endpoint, nil, fmt.Errorf("upstream model discovery failed: %s", redactProviderSecrets(err.Error(), prov))
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
		resp.Body.Close()
		if readErr != nil {
			return endpoint, nil, errors.New("failed to read upstream model listing")
		}
		if len(body) > 2<<20 {
			return endpoint, nil, errors.New("upstream model listing exceeded the 2 MiB response limit")
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return endpoint, nil, fmt.Errorf("upstream HTTP %d: provider model listing was not accessible", resp.StatusCode)
		}
		var payload any
		if err := json.Unmarshal(body, &payload); err != nil {
			return endpoint, nil, errors.New("upstream model listing was not valid JSON (provider access or HTML response)")
		}
		var obj map[string]any
		var entries []any
		switch value := payload.(type) {
		case []any:
			entries = value
		case map[string]any:
			obj = value
			if success, ok := obj["success"].(bool); ok && !success {
				return endpoint, nil, errors.New("upstream reported that model discovery was unsuccessful")
			}
			for _, key := range []string{"data", "models", "result"} {
				if list, ok := obj[key].([]any); ok {
					entries = list
					break
				}
			}
		default:
			return endpoint, nil, errors.New("upstream model listing had an unsupported format")
		}
		newModels := 0
		for _, raw := range entries {
			m, ok := parseDiscoveredModel(raw, kind, isGoogleAI)
			if !ok || seenModels[m.ID] {
				continue
			}
			seenModels[m.ID] = true
			models = append(models, m)
			newModels++
		}
		// Validate advertised next links before deciding whether to stop, even
		// when the page was empty or contained only duplicate models.
		if next := discoveryString(obj, "next"); next != "" {
			ref, err := url.Parse(next)
			if err != nil {
				return endpoint, nil, errors.New("invalid model discovery pagination URL")
			}
			nextURL := u.ResolveReference(ref)
			if err := validateDiscoveryURL(nextURL.String(), prov.BaseURL, cfg.Server.AllowInsecureLAN); err != nil {
				return endpoint, nil, err
			}
			if newModels == 0 {
				break
			}
			u = nextURL
			continue
		}
		if newModels == 0 {
			break
		}
		query := u.Query()
		switch kind {
		case "workers-ai":
			if info, ok := obj["result_info"].(map[string]any); ok {
				if total := discoveryInt(info, "total_pages", "totalPages"); total > 0 && page >= total {
					return endpoint, models, nil
				}
			}
			query.Set("page", strconv.Itoa(page+1))
		case "dashscope":
			query.Set("page_no", strconv.Itoa(page+1))
		case "fireworks":
			token := discoveryString(obj, "nextPageToken", "next_page_token")
			if token == "" || seenTokens[token] {
				return endpoint, models, nil
			}
			seenTokens[token] = true
			query.Set("pageToken", token)
		default:
			return endpoint, models, nil
		}
		u.RawQuery = query.Encode()
	}
	return endpoint, models, nil
}

func discoveryString(object map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := object[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func discoveryNumber(object map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		var value float64
		var err error
		switch raw := object[key].(type) {
		case float64:
			value = raw
		case string:
			value, err = strconv.ParseFloat(raw, 64)
		default:
			continue
		}
		if err == nil && !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 {
			return value, true
		}
	}
	return 0, false
}

func discoveryInt(object map[string]any, keys ...string) int {
	value, ok := discoveryNumber(object, keys...)
	if !ok || value > float64(int(^uint(0)>>1)) {
		return 0
	}
	return int(value)
}

func isNonChatDiscoveryCategory(category string) bool {
	for _, nonChat := range []string{"embedding", "rerank", "moderation", "text-to-speech", "speech-to-text", "audio-transcription", "whisper", "imagen", "veo"} {
		if strings.Contains(category, nonChat) {
			return true
		}
	}
	for _, token := range strings.FieldsFunc(category, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	}) {
		if token == "aqa" || token == "tts" || token == "embed" || token == "embeddings" {
			return true
		}
	}
	return false
}

func parseDiscoveredModel(raw any, kind string, isGoogleAI bool) (discoveredModel, bool) {
	object, ok := raw.(map[string]any)
	if !ok {
		if name, ok := raw.(string); ok {
			object = map[string]any{"id": name}
		} else {
			return discoveredModel{}, false
		}
	}
	id := discoveryString(object, "id", "name", "model")
	if id == "" {
		return discoveredModel{}, false
	}
	category := strings.ToLower(id + " " + discoveryString(object, "type", "task", "pipeline_tag", "sub_type"))
	if isNonChatDiscoveryCategory(category) {
		return discoveredModel{}, false
	}
	name := discoveryString(object, "display_name", "displayName", "name")
	if name == "" {
		name = id
	}
	model := discoveredModel{
		ID: id, Name: name,
		ContextWindow: discoveryInt(object, "contextWindow", "context_window", "context_length", "max_context_length", "inputTokenLimit"),
		MaxTokens:     discoveryInt(object, "maxTokens", "max_tokens", "max_output_tokens", "maxOutputTokens", "outputTokenLimit"),
	}
	if top, ok := object["top_provider"].(map[string]any); ok && model.MaxTokens == 0 {
		model.MaxTokens = discoveryInt(top, "max_completion_tokens", "max_output_tokens")
	}
	if limits, ok := object["limits"].(map[string]any); ok {
		if model.ContextWindow == 0 {
			model.ContextWindow = discoveryInt(limits, "context", "context_window", "input")
		}
		if model.MaxTokens == 0 {
			model.MaxTokens = discoveryInt(limits, "output", "max_output_tokens")
		}
	}
	if reasoning, ok := object["reasoning"].(bool); ok {
		model.Reasoning = &reasoning
	} else if parameters, ok := object["supported_parameters"].([]any); ok {
		for _, parameter := range parameters {
			if name, ok := parameter.(string); ok && (name == "reasoning" || name == "reasoning_effort") {
				reasoning := true
				model.Reasoning = &reasoning
				break
			}
		}
	}
	var inputs any
	for _, key := range []string{"inputs", "input_modalities", "inputModalities"} {
		if object[key] != nil {
			inputs = object[key]
			break
		}
	}
	if architecture, ok := object["architecture"].(map[string]any); ok && inputs == nil {
		inputs = architecture["input_modalities"]
	}
	if list, ok := inputs.([]any); ok {
		seen := map[string]bool{}
		for _, rawInput := range list {
			if input, ok := rawInput.(string); ok {
				input = strings.ToLower(strings.TrimSpace(input))
				if input != "" && !seen[input] {
					model.Inputs = append(model.Inputs, input)
					seen[input] = true
				}
			}
		}
	}
	if price, ok := object["pricing"].(map[string]any); ok {
		input, hasInput := discoveryNumber(price, "inputPerM", "input_per_million")
		output, hasOutput := discoveryNumber(price, "outputPerM", "output_per_million")
		cache, hasCache := discoveryNumber(price, "cacheReadPerM", "cache_read_per_million")
		cacheCreate, hasCacheCreate := discoveryNumber(price, "cacheCreatePerM", "cache_create_per_million", "cache_write_per_million")
		if kind == "openrouter" {
			if value, ok := discoveryNumber(price, "prompt"); ok {
				input, hasInput = value*1e6, true
			}
			if value, ok := discoveryNumber(price, "completion"); ok {
				output, hasOutput = value*1e6, true
			}
			if value, ok := discoveryNumber(price, "input_cache_read"); ok {
				cache, hasCache = value*1e6, true
			}
			if value, ok := discoveryNumber(price, "input_cache_write"); ok {
				cacheCreate, hasCacheCreate = value*1e6, true
			}
		}
		if hasInput || hasOutput || hasCache || hasCacheCreate {
			model.Pricing = &config.ModelPricingConfig{
				InputPerM:       input,
				OutputPerM:      output,
				CacheReadPerM:   cache,
				CacheCreatePerM: cacheCreate,
			}
		}
	}
	if isGoogleAI && strings.Contains(strings.ToLower(model.ID), "gemini") {
		if model.Reasoning == nil {
			r := true
			model.Reasoning = &r
		}
		if model.ContextWindow == 0 {
			model.ContextWindow = 1000000
		}
		if model.MaxTokens == 0 {
			model.MaxTokens = 65536
		}
	}
	return model, true
}

// hydrateActionAuth fills bearer credentials for probe/discover actions.
func (s *Server) hydrateActionAuth(_ context.Context, prov *config.ProviderConfig) error {
	if prov.AuthType == "" {
		prov.AuthType = "bearer"
	}
	return nil
}

func (s *Server) doProviderProbe(
	ctx context.Context,
	prov config.ProviderConfig,
	endpoint string,
	payload map[string]any,
) (int, int64, []byte, error) {
	b, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return 0, 0, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	applyProviderAuth(httpReq, prov)

	start := time.Now()
	testClient := s.noRedirectClient()
	resp, err := testClient.Do(httpReq)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		return 0, latencyMs, nil, errors.New(redactProviderSecrets(err.Error(), prov))
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	return resp.StatusCode, latencyMs, respBody, nil
}

func (s *Server) handleTestProvider(w http.ResponseWriter, r *http.Request) {
	var req providerActionReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	cfg := s.store.Get()
	prov, modelID, err := resolveActionProvider(cfg, req)
	if err != nil {
		status := http.StatusBadRequest
		if err.Error() == "provider not found" {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	if modelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "add or select at least one model ID before probing"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()

	provCopy := prov
	if err := s.hydrateActionAuth(ctx, &provCopy); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "providerId": prov.ID, "modelId": modelID, "error": err.Error()})
		return
	}

	probeReasoning := false
	for _, m := range prov.Models {
		if strings.EqualFold(m.ID, modelID) && m.Reasoning && !strings.EqualFold(m.Thinking.Mode, "off") {
			probeReasoning = true
			break
		}
	}

	endpoint := buildOpenAIChatURL(provCopy.BaseURL)
	testPayload := map[string]any{
		"model":                 modelID,
		"max_completion_tokens": 32,
		"messages": []map[string]any{{
			"role":    "user",
			"content": "Reply with exactly: OK",
		}},
	}
	if probeReasoning {
		testPayload["reasoning_effort"] = "low"
	}

	statusCode, latencyMs, respBody, err := s.doProviderProbe(ctx, provCopy, endpoint, testPayload)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"providerId": prov.ID,
			"modelId":    modelID,
			"latencyMs":  latencyMs,
			"error":      err.Error(),
		})
		return
	}

	if statusCode >= 400 {
		msg := redactProviderSecrets(strings.TrimSpace(string(respBody)), provCopy)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"providerId": prov.ID,
			"modelId":    modelID,
			"statusCode": statusCode,
			"latencyMs":  latencyMs,
			"error":      fmt.Sprintf("HTTP %d: %s", statusCode, msg),
		})
		return
	}

	var parsed struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(respBody, &parsed)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"providerId":   prov.ID,
		"modelId":      modelID,
		"statusCode":   statusCode,
		"latencyMs":    latencyMs,
		"responseId":   parsed.ID,
		"inputTokens":  parsed.Usage.PromptTokens,
		"outputTokens": parsed.Usage.CompletionTokens,
	})
}

// handleTestTools verifies whether a provider/model supports Antigravity-style
// function calling end-to-end by requesting a single ping_check tool call.
func (s *Server) handleTestTools(w http.ResponseWriter, r *http.Request) {
	var req providerActionReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	cfg := s.store.Get()
	prov, modelID, err := resolveActionProvider(cfg, req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if modelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "add or select at least one model ID before testing tools"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	provCopy := prov
	if err := s.hydrateActionAuth(ctx, &provCopy); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "providerId": prov.ID, "modelId": modelID, "error": err.Error()})
		return
	}

	gReq := &protocol.GeminiRequest{
		Tools: []protocol.GeminiTool{{
			FunctionDeclarations: []protocol.GeminiFunctionDeclaration{{
				Name:        "ping_check",
				Description: "Echo back a short status check message.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"message": map[string]any{"type": "string"},
					},
					"required": []string{"message"},
				},
			}},
		}},
		ToolConfig: &protocol.GeminiToolConfig{
			FunctionCallingConfig: &protocol.GeminiFunctionCallingConfig{
				Mode:                 "ANY",
				AllowedFunctionNames: []string{"ping_check"},
			},
		},
		Contents: []protocol.GeminiContent{{
			Role:  "user",
			Parts: []protocol.GeminiPart{{Text: "Call the ping_check tool with message \"ok\"."}},
		}},
	}
	tOpts := protocol.TranslateOptions{
		Model: config.ModelConfig{
			ID:            modelID,
			SupportsTools: true,
			MaxTokens:     1024,
			DefaultMaxOut: 1024,
		},
		Stream: false,
	}

	endpoint := buildOpenAIChatURL(provCopy.BaseURL)
	oReq, err := protocol.GeminiToOpenAI(gReq, tOpts)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	raw, _ := json.Marshal(oReq)
	var payloadMap map[string]any
	_ = json.Unmarshal(raw, &payloadMap)

	statusCode, latencyMs, respBody, err := s.doProviderProbe(ctx, provCopy, endpoint, payloadMap)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "providerId": prov.ID, "modelId": modelID, "latencyMs": latencyMs, "error": err.Error(),
		})
		return
	}
	if statusCode >= 400 {
		msg := redactProviderSecrets(strings.TrimSpace(string(respBody)), provCopy)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "providerId": prov.ID, "modelId": modelID, "statusCode": statusCode, "latencyMs": latencyMs,
			"error": fmt.Sprintf("HTTP %d: %s", statusCode, msg),
		})
		return
	}

	var gResp *protocol.GeminiResponse
	var parseErr error
	var oResp protocol.OpenAIResponse
	if parseErr = json.Unmarshal(respBody, &oResp); parseErr == nil {
		if parseErr = protocol.ValidateOpenAIUnary(&oResp); parseErr == nil {
			gResp, _ = protocol.OpenAIUnaryToGemini(&oResp, modelID)
		}
	}
	if parseErr != nil {
		parseErr = fmt.Errorf("decode upstream tool-test response: %w", parseErr)
	}

	toolCalled := false
	toolName := ""
	if gResp != nil {
		for _, c := range gResp.Candidates {
			if c.Content == nil {
				continue
			}
			for _, p := range c.Content.Parts {
				if p.FunctionCall != nil {
					toolCalled = true
					toolName = p.FunctionCall.Name
					break
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         toolCalled,
		"toolCalled": toolCalled,
		"toolName":   toolName,
		"providerId": prov.ID,
		"modelId":    modelID,
		"statusCode": statusCode,
		"latencyMs":  latencyMs,
		"error": func() string {
			if toolCalled {
				return ""
			}
			if parseErr != nil {
				return parseErr.Error()
			}
			return "upstream accepted request but did not emit a tool call"
		}(),
	})
}

func (s *Server) handleAntigravitySync(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"` // "apply" or "remove"
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&body)

	cfg := s.store.Get()
	var st antigravity.SyncStatus
	var err error
	if body.Action == "remove" {
		st, err = antigravity.RemoveSync(cfg)
	} else {
		st, err = antigravity.ApplySync(cfg)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"settingsChanged": st.SettingsChanged,
		"antigravity":     st,
	})
}

func (s *Server) handleLiveEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := s.telemetry.Subscribe()
	defer unsub()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	_, _ = io.WriteString(w, ": connected\n\n")
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: request\ndata: %s\n\n", b)
			flusher.Flush()
		case <-ticker.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleResetMetrics(w http.ResponseWriter, _ *http.Request) {
	s.telemetry.Reset()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleResetBreaker(w http.ResponseWriter, _ *http.Request) {
	s.guard.ResetAll()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
