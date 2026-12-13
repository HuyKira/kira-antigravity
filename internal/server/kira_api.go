package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"kira-antigravity/internal/antigravity"
	"kira-antigravity/internal/config"
)

// kiraModelJSON is the Studio/CLI view of a saved model.
type kiraModelJSON struct {
	ID            string                `json:"id"`
	Name          string                `json:"name"`
	IconSVG       string                `json:"iconSvg,omitempty"`
	IconURL       string                `json:"iconUrl,omitempty"`
	Enabled       bool                  `json:"enabled"`
	Reasoning     bool                  `json:"reasoning"`
	Thinking      config.ThinkingConfig `json:"thinking"`
	ContextWindow int                   `json:"contextWindow"`
	MaxTokens     int                   `json:"maxTokens"`
	Inputs        []string              `json:"inputs"`
}

func toKiraModelJSON(models []config.ModelConfig) []kiraModelJSON {
	out := make([]kiraModelJSON, 0, len(models))
	for _, m := range models {
		thinking := config.ThinkingConfig{
			Mode:         m.Thinking.Mode,
			Efforts:      append([]string(nil), m.Thinking.Efforts...),
			DefaultLevel: m.Thinking.DefaultLevel,
			BudgetTokens: m.Thinking.BudgetTokens,
		}
		out = append(out, kiraModelJSON{
			ID: m.ID, Name: m.Name, IconSVG: m.IconSVG, IconURL: m.IconURL,
			Enabled: m.Enabled, Reasoning: m.Reasoning, Thinking: thinking,
			ContextWindow: m.ContextWindow, MaxTokens: m.MaxTokens,
			Inputs: append([]string(nil), m.Inputs...),
		})
	}
	return out
}

// kiraProvider returns the config and index of the single managed provider.
func (s *Server) kiraProvider() (config.Config, int, config.ProviderConfig) {
	cfg := s.store.Get()
	config.EnsureKiraProvider(&cfg)
	idx := config.FindKiraProvider(cfg)
	return cfg, idx, cfg.Providers[idx]
}

// persistKira saves the Kira provider and syncs Antigravity when it has models.
func (s *Server) persistKira(cfg config.Config, idx int, prov config.ProviderConfig) error {
	cfg.Providers[idx] = prov
	if err := s.store.Save(cfg); err != nil {
		return err
	}
	if len(prov.Models) > 0 {
		if _, err := antigravity.ApplySync(s.store.Get()); err != nil {
			return fmt.Errorf("saved, but Antigravity sync failed: %w", err)
		}
	}
	return nil
}

// kiraKeyJSON is the Studio view of one pool key. Raw is only populated by the
// explicit reveal endpoint.
type kiraKeyJSON struct {
	ID        string `json:"id"`
	Label     string `json:"label,omitempty"`
	Masked    string `json:"masked"`
	CreatedAt string `json:"createdAt,omitempty"`
	Raw       string `json:"raw,omitempty"`
}

func toKiraKeys(prov config.ProviderConfig) []kiraKeyJSON {
	keys := prov.EffectiveKeys()
	out := make([]kiraKeyJSON, 0, len(keys))
	for _, k := range keys {
		entry := kiraKeyJSON{ID: k.ID, Label: k.Label, Masked: k.Key.Masked()}
		if !k.CreatedAt.IsZero() {
			entry.CreatedAt = k.CreatedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, entry)
	}
	return out
}

func (s *Server) writeKeyState(w http.ResponseWriter, prov config.ProviderConfig, extra map[string]any) {
	payload := map[string]any{
		"ok":          true,
		"keys":        toKiraKeys(prov),
		"keyRotation": string(prov.RotationMode()),
		"models":      toKiraModelJSON(prov.Models),
	}
	for k, v := range extra {
		payload[k] = v
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleKiraKeysList returns the key pool with masked values.
func (s *Server) handleKiraKeysList(w http.ResponseWriter, r *http.Request) {
	_, _, prov := s.kiraProvider()
	s.writeKeyState(w, prov, nil)
}

// handleKiraKey stores the API key and refreshes the catalog in one step, so a
// user only has to paste a key and press Save. A new key is appended to the pool.
func (s *Server) handleKiraKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		APIKey string `json:"apiKey"`
		Label  string `json:"label"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	key := strings.TrimSpace(body.APIKey)
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "apiKey is required"})
		return
	}

	cfg, idx, prov := s.kiraProvider()
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()

	fetched, fetchErr := config.FetchKiraTextModels(ctx, s.httpClient, key)
	prov.AddKey(config.KeyEntry{
		ID:        "key-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		Label:     strings.TrimSpace(body.Label),
		Key:       config.NewSecret(key),
		CreatedAt: time.Now().UTC(),
	})
	prov.Enabled = true
	if prov.BaseURL == "" {
		prov.BaseURL = config.DefaultKiraBaseURL
	}
	if prov.AuthType == "" {
		prov.AuthType = "bearer"
	}
	if fetched != nil {
		prov.Models = config.MergeKiraModels(fetched, prov.Models)
	}
	if err := s.persistKira(cfg, idx, prov); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	extra := map[string]any{}
	if fetchErr != nil {
		// Saving the key is still useful (the catalog can be refreshed later),
		// but the caller must see why no models arrived.
		extra["warning"] = fetchErr.Error()
	}
	s.writeKeyState(w, prov, extra)
}

// handleKiraKeyRemove deletes one pool key by ID.
func (s *Server) handleKiraKeyRemove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id is required"})
		return
	}
	cfg, idx, prov := s.kiraProvider()
	if !prov.RemoveKey(id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "key not found"})
		return
	}
	// Keep the provider enabled as long as a credential remains.
	if prov.HasKeys() {
		prov.Enabled = true
	} else {
		prov.Enabled = false
	}
	if err := s.persistKira(cfg, idx, prov); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	s.writeKeyState(w, prov, nil)
}

// handleKiraKeyReveal returns one raw key. This is the only endpoint that ever
// emits a secret, and the loopback admin guards still apply.
func (s *Server) handleKiraKeyReveal(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	id := strings.TrimSpace(body.ID)
	_, _, prov := s.kiraProvider()
	for _, k := range prov.EffectiveKeys() {
		if k.ID == id {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": k.ID, "raw": k.Key.Expose()})
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "key not found"})
}

// handleKiraKeyRotation sets round-robin or random selection.
func (s *Server) handleKiraKeyRotation(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	mode := config.KeyRotationMode(strings.ToLower(strings.TrimSpace(body.Mode)))
	if !mode.IsValid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode must be round-robin or random"})
		return
	}
	cfg, idx, prov := s.kiraProvider()
	prov.KeyRotation = mode
	if err := s.persistKira(cfg, idx, prov); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	s.writeKeyState(w, prov, nil)
}

// handleKiraModelsRefresh re-downloads the catalog using the saved key.
func (s *Server) handleKiraModelsRefresh(w http.ResponseWriter, r *http.Request) {
	cfg, idx, prov := s.kiraProvider()
	if !prov.HasKeys() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "save your Kira API key first"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()

	fetched, err := config.FetchKiraTextModels(ctx, s.httpClient, prov.NextKey().Expose())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	prov.Models = config.MergeKiraModels(fetched, prov.Models)
	if err := s.persistKira(cfg, idx, prov); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "models": toKiraModelJSON(prov.Models)})
}

// handleKiraModels saves which catalog models Antigravity should expose. The
// request only carries enabled IDs; context/maxOut stay exactly as the Kira API
// reported them.
func (s *Server) handleKiraModels(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled []string `json:"enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	cfg, idx, prov := s.kiraProvider()
	if len(prov.Models) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "save your Kira API key first"})
		return
	}

	want := make(map[string]bool, len(body.Enabled))
	for _, id := range body.Enabled {
		if id = strings.TrimSpace(id); id != "" {
			want[strings.ToLower(id)] = true
		}
	}
	unknown := make([]string, 0)
	known := make(map[string]bool, len(prov.Models))
	for i := range prov.Models {
		id := strings.ToLower(prov.Models[i].ID)
		known[id] = true
		prov.Models[i].Enabled = want[id]
		if want[id] {
			delete(want, id)
		}
	}
	for id := range want {
		if !known[id] {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":   "unknown model IDs (refresh the catalog first)",
			"unknown": unknown,
		})
		return
	}
	if err := s.persistKira(cfg, idx, prov); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "models": toKiraModelJSON(prov.Models)})
}

// isSupportedKiraEffort reports whether an effort name can be exposed in
// Antigravity's thinking-effort picker.
func isSupportedKiraEffort(e string) bool {
	switch e {
	case "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		return true
	default:
		return false
	}
}

// handleKiraModelUpdate updates one model's thinking effort configuration
// (enable/disable, supported effort levels, and default level).
func (s *Server) handleKiraModelUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID        string `json:"id"`
		Reasoning bool   `json:"reasoning"`
		Thinking  struct {
			Mode         string   `json:"mode"`
			Efforts      []string `json:"efforts"`
			DefaultLevel string   `json:"defaultLevel"`
			BudgetTokens int      `json:"budgetTokens"`
		} `json:"thinking"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id is required"})
		return
	}

	cfg, idx, prov := s.kiraProvider()
	targetIdx := -1
	for i := range prov.Models {
		if strings.EqualFold(prov.Models[i].ID, id) {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "model not found"})
		return
	}

	efforts := make([]string, 0, len(body.Thinking.Efforts))
	seen := make(map[string]bool, len(body.Thinking.Efforts))
	for _, raw := range body.Thinking.Efforts {
		e := strings.ToLower(strings.TrimSpace(raw))
		if e == "" {
			continue
		}
		if !isSupportedKiraEffort(e) {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("unsupported thinking effort %q (allowed: minimal, low, medium, high, xhigh, max, ultra)", raw),
			})
			return
		}
		if !seen[e] {
			seen[e] = true
			efforts = append(efforts, e)
		}
	}

	mode := strings.ToLower(strings.TrimSpace(body.Thinking.Mode))
	reasoning := body.Reasoning && mode != "off"
	if !reasoning {
		mode = "off"
	} else if mode != "anthropic-adaptive" {
		mode = "enabled"
	}

	if len(efforts) == 0 {
		efforts = config.DefaultKiraThinking().Efforts
	}

	defaultLevel := strings.ToLower(strings.TrimSpace(body.Thinking.DefaultLevel))
	if defaultLevel != "" && !isSupportedKiraEffort(defaultLevel) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("unsupported default effort %q", body.Thinking.DefaultLevel),
		})
		return
	}
	inEfforts := false
	for _, e := range efforts {
		if e == defaultLevel {
			inEfforts = true
			break
		}
	}
	if !inEfforts {
		defaultLevel = efforts[0]
		for _, e := range efforts {
			if e == "high" {
				defaultLevel = "high"
				break
			}
		}
	}

	budget := body.Thinking.BudgetTokens
	if budget < 0 {
		budget = 0
	}
	prov.Models[targetIdx].Reasoning = reasoning
	prov.Models[targetIdx].Thinking = config.ThinkingConfig{
		Mode:         mode,
		Efforts:      efforts,
		DefaultLevel: defaultLevel,
		BudgetTokens: budget,
	}

	if err := s.persistKira(cfg, idx, prov); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "models": toKiraModelJSON(prov.Models)})
}
