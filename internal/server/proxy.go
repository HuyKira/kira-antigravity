package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"kira-antigravity/internal/config"
	"kira-antigravity/internal/protocol"
	"kira-antigravity/internal/router"
	"kira-antigravity/internal/telemetry"
)

func (s *Server) handleGeminiProxy(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	// Model discovery: GET /v1beta/models or GET /models
	if r.Method == http.MethodGet && (path == "/v1beta/models" || path == "/models" || path == "/v1beta/models/" || path == "/models/") {
		s.handleListModels(w, r)
		return
	}

	if r.Method != http.MethodPost {
		writeGeminiError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	requestedModel, action, ok := parseGeminiActionPath(path)
	if !ok {
		writeGeminiError(w, http.StatusNotFound, "unsupported Gemini endpoint: "+path)
		return
	}

	// Read bounded body (32MB max for multimodal image/video uploads)
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		writeGeminiError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	cfg := s.store.Get()
	index := router.NewModelIndex(cfg)
	// Support explicit variant effort encoded as "<model>@<effort>" (e.g.
	// "qwen4-max@high"). A literal configured model ID containing '@' wins
	// over suffix stripping so IDs like "foo@bar" stay routable.
	requestedModel, explicitEffort := splitModelEffortSuffixWithIndex(index, requestedModel)
	if shouldPassthroughGeminiWithIndex(r, index, requestedModel) {
		s.handleGeminiUpstreamPassthrough(w, r, rawBody)
		return
	}
	if shouldRejectUnmappedNativeGeminiWithIndex(r, index, requestedModel) {
		writeGeminiError(w, http.StatusNotFound, fmt.Sprintf("unmapped Gemini model %q cannot be routed; choose a configured Kira model", requestedModel))
		return
	}

	var gReq protocol.GeminiRequest
	if err := json.Unmarshal(rawBody, &gReq); err != nil {
		writeGeminiError(w, http.StatusBadRequest, "invalid Gemini JSON request: "+err.Error())
		return
	}

	// Fast local token estimation for :countTokens
	if action == "countTokens" {
		sig := protocol.ExtractRequestSignals(&gReq)
		writeJSON(w, http.StatusOK, map[string]int{
			"totalTokens": sig.ApproxInputTokens,
		})
		return
	}

	release, err := s.guard.Acquire()
	if err != nil {
		// Local guardrail rejections look identical to upstream quota 429s
		// otherwise; tag them so debug output is unambiguous.
		w.Header().Set("Retry-After", "5")
		writeGeminiError(w, http.StatusTooManyRequests, "[kira-antigravity local guardrail] "+err.Error())
		return
	}
	defer release()

	sig := protocol.ExtractRequestSignals(&gReq)
	subagentMode := router.NormalizeSubagentMode(sig.SubagentMode)
	plan, err := router.ResolveWithIndex(cfg, index, requestedModel, sig, s.guard)
	if err != nil {
		writeGeminiError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	// Apply explicit @effort from model picker unless background-guard already
	// lowered it or an explicit subagent route owns the request; carry it onto
	// reasoning fallbacks too so a failover keeps the effort picked in the catalog.
	if explicitEffort != "" && !sig.IsCompaction && plan.Primary.Reason != "background-guard" && !strings.HasPrefix(plan.Primary.Reason, "subagent:") {
		if plan.Primary.EffortOverride == "" {
			plan.Primary.EffortOverride = explicitEffort
		}
		for i := range plan.Fallbacks {
			if plan.Fallbacks[i].EffortOverride == "" && plan.Fallbacks[i].Model.Reasoning {
				plan.Fallbacks[i].EffortOverride = explicitEffort
			}
		}
	}

	isStream := action == "streamGenerateContent"
	wantSSE := strings.EqualFold(r.URL.Query().Get("alt"), "sse")
	if isStream && !wantSSE {
		// Default to SSE when Accept asks for event-stream
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			wantSSE = true
		}
	}

	targets := append([]router.ResolvedTarget{plan.Primary}, plan.Fallbacks...)
	reqID := newRequestID()
	start := time.Now()

	var lastErr error
	var lastStatus int
	var skipped []string
	var skippedContext int
	var chain []telemetry.FallbackAttempt
	var rootClass ErrorClass
	var rootStatus int
	var rootRef, rootSummary string
	rootSet := false
	failedContextWindow := 0
	failedPayloadEndpoints := map[string]bool{}
	payloadErrAttempts := 0

	for attemptIdx, target := range targets {
		// #1 (fallback storm): once the client has gone away or the request
		// deadline expired, every remaining attempt is guaranteed to fail the same
		// way. Continuing would walk the whole fallback list, burn each provider's
		// circuit breaker, and flood telemetry with thousands of phantom 504s
		// inside a couple of milliseconds.
		if ctxErr := r.Context().Err(); ctxErr != nil {
			if !rootSet {
				rootSet = true
				rootStatus = upstreamContextStatus(ctxErr)
				rootClass, rootSummary, _, _ = classifyUpstreamError(rootStatus, ctxErr)
				rootRef = target.Ref
			}
			break
		}
		// #5 (context overflow): a fallback only helps if it can hold the prompt.
		// Candidates whose window is not larger than the one that just overflowed
		// cannot succeed, so they are skipped instead of being tried and failed.
		if failedContextWindow > 0 && target.Model.ContextWindow > 0 && target.Model.ContextWindow <= failedContextWindow {
			skippedContext++
			continue
		}
		// #1b (fallback storm): a payload error is a property of the request, not
		// of the target. Every other key and model served by the same endpoint
		// will reject it identically, so those are skipped instead of burning
		// the whole fallback list on one bad parameter.
		if len(failedPayloadEndpoints) > 0 && failedPayloadEndpoints[providerEndpointKey(target.Provider)] {
			continue
		}
		fallbackUsed := attemptIdx > 0
		if fallbackUsed && !s.guard.AllowProvider(target.Provider.ID) {
			// Breaker open for this fallback: skip it without counting an
			// attempt or recording a failure. The primary (attemptIdx 0) is
			// never skipped: the router already decided it, including the
			// all-breakers-open case. AllowProvider grants a half-open probe
			// slot only when it returns true, and every allowed target below
			// records a terminal outcome (Success/Failure/Neutral) that
			// releases the slot, so the check cannot leak a probe.
			skipped = append(skipped, target.Ref)
			continue
		}
		var statusCode int
		var ttftMs int64
		var usage protocol.UsageSnapshot
		var callErr error
		approxIn := sig.ApproxInputTokens
		attemptReq := &gReq
		if cfg.Antigravity.EnableContextTrim {
			var trimmed bool
			var trimErr error
			attemptReq, trimmed, trimErr = protocol.TrimGeminiContext(&gReq, target.Model)
			if trimErr != nil {
				statusCode, callErr = http.StatusBadRequest, trimErr
			} else if trimmed {
				approxIn = protocol.ExtractRequestSignals(attemptReq).ApproxInputTokens
			}
		}
		var actualEffort string
		if callErr == nil {
			statusCode, ttftMs, usage, callErr = s.executeOpenAITarget(r.Context(), w, cfg, attemptReq, target, isStream, wantSSE, &actualEffort, approxIn)
		}
		latencyMs := time.Since(start).Milliseconds()
		routeReason := target.Reason
		if len(skipped) > 0 {
			routeReason += " (breaker-skipped: " + strings.Join(skipped, ", ") + ")"
		}
		if callErr == nil {
			s.guard.RecordSuccess(target.Provider.ID)
			if s.telemetry != nil {
				s.telemetry.Record(telemetry.RequestEvent{
					ID:                reqID,
					Timestamp:         time.Now().UTC(),
					RequestedModel:    requestedModel,
					ProviderID:        target.Provider.ID,
					ModelID:           target.Model.ID,
					ModelRef:          target.Ref,
					RouteReason:       routeReason,
					SubagentMode:      subagentMode,
					Effort:            actualEffort,
					Stream:            isStream,
					FallbackUsed:      fallbackUsed,
					StatusCode:        statusCode,
					LatencyMs:         latencyMs,
					TTFTMs:            ttftMs,
					InputTokens:       usage.InputTokens,
					OutputTokens:      usage.OutputTokens,
					CacheReadTokens:   usage.CacheReadTokens,
					CacheCreateTokens: usage.CacheCreationToken,
					CacheUnknown:      usage.CacheUnknown,
					EstimatedCostUSD:  estimatedCostUSD(target.Model.Pricing, usage),
					ContextWindow:     target.Model.ContextWindow,
				})
			}
			return
		}

		// Redact any secrets before classifying or recording error
		safeErr := redactProviderSecrets(callErr.Error(), target.Provider)
		lastErr = &redactedError{msg: safeErr, cause: callErr}
		lastStatus = statusCode
		errClass, errSummary, isCtxOverflow, isModeration := classifyUpstreamError(statusCode, lastErr)
		if !rootSet {
			rootSet = true
			rootClass = errClass
			rootStatus = statusCode
			rootRef = target.Ref
			rootSummary = errSummary
		}
		chain = append(chain, telemetry.FallbackAttempt{
			ModelRef:   target.Ref,
			Class:      string(errClass),
			StatusCode: statusCode,
			LatencyMs:  latencyMs,
		})

		// #5/#6: a prompt that is too large or was refused by moderation is not
		// the provider's fault. Tripping its breaker would shut out a healthy
		// provider for every later request that could have fit.
		if r.Context().Err() == nil && !isCtxOverflow && !isModeration && (statusCode == 0 || statusCode >= 500 || statusCode == http.StatusTooManyRequests ||
			(errors.Is(callErr, errStreamCommitted) && !errors.Is(callErr, context.Canceled))) {
			s.guard.RecordFailure(target.Provider.ID, string(errClass)+": "+sanitizeTelemetryError(statusCode, safeErr))
		} else {
			// Neutral terminal outcomes (non-retryable 4xx, client cancellation,
			// context overflow, moderation): neither a provider failure nor a
			// success. Still release any half-open probe slot so the provider is
			// not excluded forever.
			s.guard.RecordNeutral(target.Provider.ID)
		}

		recordedStatus := statusCode
		if recordedStatus == 0 {
			if ctxErr := r.Context().Err(); ctxErr != nil {
				recordedStatus = upstreamContextStatus(ctxErr)
			} else {
				recordedStatus = http.StatusBadGateway
			}
		}
		if s.telemetry != nil {
			s.telemetry.Record(telemetry.RequestEvent{
				ID:             reqID,
				Timestamp:      time.Now().UTC(),
				RequestedModel: requestedModel,
				ProviderID:     target.Provider.ID,
				ModelID:        target.Model.ID,
				ModelRef:       target.Ref,
				RouteReason:    routeReason,
				SubagentMode:   subagentMode,
				Effort:         actualEffort,
				Stream:         isStream,
				FallbackUsed:   fallbackUsed,
				StatusCode:     recordedStatus,
				LatencyMs:      latencyMs,
				ErrorClass:     string(errClass),
				Error:          string(errClass) + ": " + telemetrySummary(statusCode, errClass),
			})
		}

		// If headers were already committed to the client stream, we cannot retry/fallback.
		if errors.Is(callErr, errStreamCommitted) {
			return
		}
		// The client is gone: the request is over, whatever the upstream said.
		if ctxErr := r.Context().Err(); ctxErr != nil {
			if !rootSet {
				rootSet = true
				rootStatus = upstreamContextStatus(ctxErr)
				rootClass, rootSummary, _, _ = classifyUpstreamError(rootStatus, ctxErr)
				rootRef = target.Ref
			}
			break
		}
		if isCtxOverflow && target.Model.ContextWindow > failedContextWindow {
			failedContextWindow = target.Model.ContextWindow
		}
		// Fallback policy is operator-configurable via routing.fallbackOnStatuses.
		// Empty policy keeps the historical behavior: transport errors, 5xx,
		// 429, 408 and context-budget overflow onto a larger fallback.
		if isPayloadErrorClass(errClass) {
			failedPayloadEndpoints[providerEndpointKey(target.Provider)] = true
			payloadErrAttempts++
			if payloadErrAttempts >= maxPayloadErrorAttempts {
				break
			}
		}
		if !shouldFallbackStatus(cfg.Routing, statusCode, lastErr, isCtxOverflow) {
			break
		}
	}

	finalStatus := rootStatus
	if finalStatus == 0 {
		finalStatus = lastStatus
	}
	if finalStatus < 400 {
		if ctxErr := r.Context().Err(); ctxErr != nil {
			finalStatus = upstreamContextStatus(ctxErr)
		} else {
			finalStatus = http.StatusBadGateway
		}
	}
	role := strings.TrimSpace(subagentMode)
	if role == "" {
		role = strings.TrimSpace(plan.Primary.Reason)
	}
	if role == "" {
		role = "direct"
	}
	if rootSet {
		if s.telemetry != nil {
			s.telemetry.RecordError(telemetry.ErrorRecord{
				ID:             reqID,
				Timestamp:      time.Now().UTC(),
				RequestedModel: requestedModel,
				Role:           role,
				RootModelRef:   rootRef,
				RootClass:      string(rootClass),
				RootStatus:     rootStatus,
				RootSummary:    telemetrySummary(rootStatus, rootClass),
				Attempts:       len(chain),
				SkippedBreaker: len(skipped),
				SkippedContext: skippedContext,
				LatencyMs:      time.Since(start).Milliseconds(),
				Chain:          chain,
			})
		}
		writeGeminiError(w, finalStatus, formatUserFacingError(role, rootRef, rootClass, finalStatus, rootSummary, len(chain), len(skipped), skippedContext))
		return
	}
	msg := "all upstream targets failed"
	if lastErr != nil {
		msg = lastErr.Error()
	}
	if len(skipped) > 0 {
		msg += " (skipped, breaker open: " + strings.Join(skipped, ", ") + ")"
	}
	writeGeminiError(w, finalStatus, msg)
}

var errStreamCommitted = errors.New("stream already committed to client")

func estimatedCostUSD(pricing *config.ModelPricingConfig, usage protocol.UsageSnapshot) float64 {
	if pricing == nil {
		return 0
	}
	cost := (float64(usage.InputTokens)*pricing.InputPerM +
		float64(usage.OutputTokens)*pricing.OutputPerM +
		float64(usage.CacheReadTokens)*pricing.CacheReadPerM +
		float64(usage.CacheCreationToken)*pricing.CacheCreatePerM) / 1_000_000
	return telemetry.SanitizeEstimatedCost(cost)
}

// splitModelEffortSuffix separates "<model>@<effort>" picker variants from
// literal model IDs. A configured literal ID containing '@' is never split;
// otherwise the suffix is treated as an effort override only when it names a
// known reasoning effort level.
func splitModelEffortSuffix(cfg config.Config, requestedModel string) (model, effort string) {
	return splitModelEffortSuffixWithIndex(router.NewModelIndex(cfg), requestedModel)
}

func splitModelEffortSuffixWithIndex(index *router.ModelIndex, requestedModel string) (model, effort string) {
	model = strings.TrimSpace(requestedModel)
	at := strings.LastIndex(model, "@")
	if at <= 0 || at >= len(model)-1 {
		return model, ""
	}
	if _, ok := index.ResolveExplicit(model); ok {
		return model, ""
	}
	suffix := strings.ToLower(strings.TrimSpace(model[at+1:]))
	switch suffix {
	case "off", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		head := strings.TrimSpace(model[:at])
		if target, ok := splitBYOMEffortMarker(head); ok {
			_, headConfigured := index.ResolveExplicit(head)
			_, targetConfigured := index.ResolveExplicit(target)
			if !headConfigured && targetConfigured {
				return target, suffix
			}
		}
		return head, suffix
	}
	return model, ""
}

// splitBYOMEffortMarker recognizes only the private marker syntax emitted for
// collision-safe catalog URLs. Literal configured IDs continue to win first.
func splitBYOMEffortMarker(head string) (string, bool) {
	const marker = "@~byom"
	at := strings.LastIndex(head, marker)
	if at < 0 {
		return "", false
	}
	tail := head[at+len(marker):]
	if tail == "" {
		return head[:at], true
	}
	if len(tail) < 2 || tail[0] != '-' {
		return "", false
	}
	for i := 1; i < len(tail); i++ {
		if tail[i] < '0' || tail[i] > '9' {
			return "", false
		}
	}
	return head[:at], true
}

func (s *Server) handleListModels(w http.ResponseWriter, _ *http.Request) {
	cfg := s.store.Get()
	list := protocol.GeminiModelList{
		Models: make([]protocol.GeminiModelInfo, 0),
	}
	for _, p := range cfg.Providers {
		if !p.Enabled {
			continue
		}
		for _, m := range p.Models {
			// Hidden models stay routable but must not leak into Gemini model
			// discovery, the same way they are omitted from the Kira catalog.
			if !m.Enabled || m.Hidden {
				continue
			}
			alias := m.Alias
			if alias == "" {
				alias = strings.ToLower(m.ID)
			}
			list.Models = append(list.Models, protocol.GeminiModelInfo{
				Name:                       "models/" + alias,
				DisplayName:                fmt.Sprintf("%s [%s]", m.Name, p.Name),
				Description:                fmt.Sprintf("Kira AI (%s) — inputs: %s", p.ID, strings.Join(m.Inputs, ",")),
				InputTokenLimit:            m.ContextWindow,
				OutputTokenLimit:           m.MaxTokens,
				SupportedGenerationMethods: []string{"generateContent", "streamGenerateContent", "countTokens"},
			})
		}
	}
	writeJSON(w, http.StatusOK, list)
}

func parseGeminiActionPath(path string) (model string, action string, ok bool) {
	// Support:
	//   /v1beta/models/<model>:<action>
	//   /v1/models/<model>:<action>
	//   /models/<model>:<action>
	//   /models/<prefix>/v1beta/models/<model>:<action>
	//   including model IDs containing "models/" (e.g. accounts/fireworks/models/deepseek-v3)
	p := strings.TrimPrefix(path, "/")
	var rest string
	switch {
	case strings.Contains(p, "v1beta/models/"):
		idx := strings.Index(p, "v1beta/models/")
		rest = p[idx+len("v1beta/models/"):]
	case strings.Contains(p, "v1/models/"):
		idx := strings.Index(p, "v1/models/")
		rest = p[idx+len("v1/models/"):]
	case strings.HasPrefix(p, "models/"):
		rest = strings.TrimPrefix(p, "models/")
	default:
		idx := strings.Index(p, "models/")
		if idx < 0 {
			return "", "", false
		}
		rest = p[idx+len("models/"):]
	}
	colon := strings.LastIndex(rest, ":")
	if colon <= 0 || colon == len(rest)-1 {
		return "", "", false
	}
	model = strings.TrimSpace(rest[:colon])
	action = strings.TrimSpace(rest[colon+1:])
	switch action {
	case "generateContent", "streamGenerateContent", "countTokens":
		return model, action, true
	default:
		return "", "", false
	}
}

func hasVersionedOrOpenAISuffix(baseURL string) bool {
	low := strings.ToLower(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	for _, suf := range []string{"/v1", "/v2", "/v3", "/v4", "/v1beta", "/v1beta/openai", "/openai"} {
		if strings.HasSuffix(low, suf) {
			return true
		}
	}
	return false
}

func buildOpenAIChatURL(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(b, "/chat/completions") {
		return b
	}
	if hasVersionedOrOpenAISuffix(b) {
		return b + "/chat/completions"
	}
	return b + "/v1/chat/completions"
}

func (s *Server) executeOpenAITarget(
	ctx context.Context,
	w http.ResponseWriter,
	cfg config.Config,
	gReq *protocol.GeminiRequest,
	target router.ResolvedTarget,
	isStream bool,
	wantSSE bool,
	actualEffort *string,
	approxTokens ...int,
) (int, int64, protocol.UsageSnapshot, error) {
	var approxInputTokens int
	if len(approxTokens) > 0 {
		approxInputTokens = approxTokens[0]
	}
	baseURL, err := config.ExpandProviderURL(target.Provider.BaseURL, target.Provider.AccountID)
	if err != nil {
		return http.StatusBadRequest, 0, protocol.UsageSnapshot{}, err
	}
	endpoint := buildOpenAIChatURL(baseURL)
	oReq, err := protocol.GeminiToOpenAI(gReq, protocol.TranslateOptions{
		Model:              target.Model,
		Stream:             isStream,
		EffortOverride:     target.EffortOverride,
		TargetRef:          target.Ref,
		ChatEndpoint:       endpoint,
		ApproxInputTokens:  approxInputTokens,
		GoogleOpenAICompat: isGoogleOpenAICompatBase(baseURL),
	})
	if err != nil {
		return http.StatusBadRequest, 0, protocol.UsageSnapshot{}, err
	}
	if actualEffort != nil {
		*actualEffort = strings.ToLower(strings.TrimSpace(oReq.ReasoningEffort))
	}
	payload, err := json.Marshal(oReq)
	if err != nil {
		return http.StatusInternalServerError, 0, protocol.UsageSnapshot{}, err
	}
	reqStart := time.Now()
	retries := max(0, cfg.Guardrails.MaxRetries)

	var resp *http.Response
	var reqErr error
	for try := 0; try <= retries; try++ {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return http.StatusBadRequest, 0, protocol.UsageSnapshot{}, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if isStream {
			httpReq.Header.Set("Accept", "text/event-stream")
		}
		// OpenAI-compatible endpoints default to Bearer when AuthType is unset,
		// while preserving explicit apiKey (x-api-key) or none.
		p := target.Provider
		if p.AuthType == "" {
			p.AuthType = "bearer"
		}
		applyProviderAuth(httpReq, p)

		resp, reqErr = s.httpClient.Do(httpReq)
		if reqErr == nil && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			break
		}
		if resp != nil && (reqErr != nil || try < retries) {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			resp = nil
		}
		if try < retries {
			select {
			case <-ctx.Done():
				return upstreamContextStatus(ctx.Err()), 0, protocol.UsageSnapshot{}, ctx.Err()
			case <-time.After(time.Duration(250*(try+1)) * time.Millisecond):
			}
		}
	}
	if reqErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return upstreamContextStatus(ctxErr), 0, protocol.UsageSnapshot{}, ctxErr
		}
		return http.StatusBadGateway, 0, protocol.UsageSnapshot{}, fmt.Errorf("upstream network error (%s): %w", target.Provider.ID, reqErr)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return resp.StatusCode, 0, protocol.UsageSnapshot{}, fmt.Errorf("upstream %s HTTP %d: %s", target.Provider.ID, resp.StatusCode, parseUpstreamErrorMessage(string(errBody)))
	}

	toolCtx := protocol.NewToolResponseContext(gReq)
	toolCtx.ChatEndpoint = endpoint
	if !isStream {
		ttft := time.Since(reqStart).Milliseconds()
		var oResp protocol.OpenAIResponse
		if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&oResp); err != nil {
			return http.StatusBadGateway, ttft, protocol.UsageSnapshot{}, fmt.Errorf("decode openai unary response: %w", err)
		}
		if err := protocol.ValidateOpenAIUnary(&oResp); err != nil {
			return http.StatusBadGateway, ttft, protocol.UsageSnapshot{}, err
		}
		gResp, usage := protocol.OpenAIUnaryToGemini(&oResp, target.Ref, toolCtx)
		w.Header().Set("X-Kira-Provider", target.Provider.ID)
		w.Header().Set("X-Kira-Model", target.Model.ID)
		w.Header().Set("X-Kira-Route", target.Reason)
		writeJSON(w, http.StatusOK, gResp)
		return http.StatusOK, ttft, usage, nil
	}

	return s.writeGeminiStreamResponse(w, reqStart, wantSSE, target, func(emit func(*protocol.GeminiResponse) error) (protocol.UsageSnapshot, error) {
		return protocol.StreamOpenAIToGemini(resp.Body, target.Ref, emit, toolCtx)
	})
}

func (s *Server) writeGeminiStreamResponse(
	w http.ResponseWriter,
	reqStart time.Time,
	wantSSE bool,
	target router.ResolvedTarget,
	run func(emit func(*protocol.GeminiResponse) error) (protocol.UsageSnapshot, error),
) (int, int64, protocol.UsageSnapshot, error) {
	flusher, _ := w.(http.Flusher)
	var firstChunk bool
	var ttftMs int64
	var arrayStarted bool
	commit := func() {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Kira-Provider", target.Provider.ID)
		w.Header().Set("X-Kira-Model", target.Model.ID)
		w.Header().Set("X-Kira-Route", target.Reason)
		if wantSSE {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(http.StatusOK)
		if !wantSSE {
			_, _ = io.WriteString(w, "[")
		}
	}
	usage, streamErr := run(func(chunk *protocol.GeminiResponse) error {
		if !firstChunk {
			firstChunk = true
			ttftMs = time.Since(reqStart).Milliseconds()
			// Nothing may be written to the client before the first chunk:
			// a stream that dies before producing anything (empty/garbage
			// upstream SSE) must stay uncommitted so the proxy loop can
			// record the failure and try the next fallback target.
			commit()
		}
		b, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		if wantSSE {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return err
			}
		} else {
			if arrayStarted {
				if _, err := io.WriteString(w, ",\n"); err != nil {
					return err
				}
			}
			arrayStarted = true
			if _, err := w.Write(b); err != nil {
				return err
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})
	if streamErr == nil && !firstChunk {
		// A translator that succeeds without emitting anything must still
		// produce a well-formed response (headers plus an empty JSON array
		// or an empty event stream), exactly as before the deferred commit.
		commit()
	}
	if !wantSSE && streamErr == nil {
		_, _ = io.WriteString(w, "]")
		if flusher != nil {
			flusher.Flush()
		}
	}
	if streamErr != nil {
		if !firstChunk {
			// Failed before any client bytes were written: report the
			// failure without errStreamCommitted so fallback stays possible,
			// and drop the account header staged for this attempt so it
			// cannot leak onto a later fallback's response.
			w.Header().Del("X-Kira-Account")
			return http.StatusBadGateway, ttftMs, usage, streamErr
		}
		return http.StatusOK, ttftMs, usage, fmt.Errorf("%w: %v", errStreamCommitted, streamErr)
	}
	return http.StatusOK, ttftMs, usage, nil
}

func applyProviderAuth(req *http.Request, p config.ProviderConfig) {
	// Apply custom headers first so explicit AuthType / APIKey cannot be silently overridden.
	for k, v := range p.CustomHeaders {
		tk := strings.TrimSpace(k)
		if tk == "" || strings.EqualFold(tk, "host") || strings.EqualFold(tk, "content-length") {
			continue
		}
		req.Header.Set(tk, v)
	}
	key := p.NextKey().Expose()
	if key != "" {
		switch p.AuthType {
		case "bearer":
			req.Header.Set("Authorization", "Bearer "+key)
		case "none":
			// no auth header
		default:
			req.Header.Set("x-api-key", key)
		}
	}
}

func redactProviderSecrets(input string, p config.ProviderConfig) string {
	secrets := make([]config.SecretString, 0, 1+len(p.Keys)+len(p.CustomHeaders))
	secrets = append(secrets, p.APIKey)
	for _, k := range p.Keys {
		secrets = append(secrets, k.Key)
	}
	for _, v := range p.CustomHeaders {
		if len(strings.TrimSpace(v)) >= 6 {
			secrets = append(secrets, config.NewSecret(v))
		}
	}
	return config.RedactText(input, secrets...)
}

// sanitizeTelemetryError strips echoed upstream request/JSON bodies before persisting
// errors to metrics.json so prompt or tool content never leaks into telemetry.
func sanitizeTelemetryError(statusCode int, safeErr string) string {
	if safeErr == "" {
		return ""
	}
	if strings.Contains(safeErr, "stream already committed") {
		return "stream interrupted mid-response"
	}
	if strings.Contains(safeErr, "upstream network error") {
		return "upstream network error"
	}
	if statusCode >= 400 {
		return fmt.Sprintf("upstream HTTP %d", statusCode)
	}
	if len(safeErr) > 120 {
		return safeErr[:120]
	}
	return safeErr
}

func shouldRejectUnmappedNativeGemini(r *http.Request, cfg config.Config, requestedModel string) bool {
	return shouldRejectUnmappedNativeGeminiWithIndex(r, router.NewModelIndex(cfg), requestedModel)
}

func shouldRejectUnmappedNativeGeminiWithIndex(r *http.Request, index *router.ModelIndex, requestedModel string) bool {
	model := strings.ToLower(strings.TrimSpace(requestedModel))
	if !strings.HasPrefix(model, "gemini-") || index.IsExplicitlyConfigured(requestedModel) {
		return false
	}
	if strings.TrimSpace(r.Header.Get("x-goog-api-key")) == "kira-antigravity-local" ||
		strings.TrimSpace(r.URL.Query().Get("key")) == "kira-antigravity-local" {
		return true
	}
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	return len(authHdr) > len("bearer ") && strings.EqualFold(authHdr[:len("bearer ")], "bearer ") &&
		strings.TrimSpace(authHdr[len("bearer "):]) == "kira-antigravity-local"
}

func shouldPassthroughGemini(r *http.Request, cfg config.Config, requestedModel string) bool {
	return shouldPassthroughGeminiWithIndex(r, router.NewModelIndex(cfg), requestedModel)
}

func shouldPassthroughGeminiWithIndex(r *http.Request, index *router.ModelIndex, requestedModel string) bool {
	if index.IsExplicitlyConfigured(requestedModel) {
		return false
	}
	if key := strings.TrimSpace(r.Header.Get("x-goog-api-key")); key != "" && key != "kira-antigravity-local" {
		return true
	}
	if qk := strings.TrimSpace(r.URL.Query().Get("key")); qk != "" && qk != "kira-antigravity-local" {
		return true
	}
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHdr) > len("bearer ") && strings.EqualFold(authHdr[:len("bearer ")], "bearer ") {
		tok := strings.TrimSpace(authHdr[len("bearer "):])
		if tok != "" && tok != "kira-antigravity-local" {
			return true
		}
	}
	return false
}

func (s *Server) handleGeminiUpstreamPassthrough(w http.ResponseWriter, r *http.Request, rawBody []byte) {
	base := strings.TrimRight(s.geminiUpstreamURL, "/")
	if base == "" {
		base = "https://generativelanguage.googleapis.com"
	}
	targetURL := base + r.URL.RequestURI()
	req, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		writeGeminiError(w, http.StatusBadGateway, "upstream request error: "+err.Error())
		return
	}
	copyForwardHeaders(req.Header, r.Header, true)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		writeGeminiError(w, http.StatusBadGateway, "upstream error: "+err.Error())
		return
	}
	defer resp.Body.Close()

	copyResponseHeaders(w.Header(), resp.Header, false)
	w.WriteHeader(resp.StatusCode)
	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 16*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if rerr != nil {
			return
		}
	}
}

func writeGeminiError(w http.ResponseWriter, code int, msg string) {
	status := "INTERNAL"
	switch code {
	case http.StatusBadRequest:
		status = "INVALID_ARGUMENT"
	case http.StatusUnauthorized, http.StatusForbidden:
		status = "PERMISSION_DENIED"
	case http.StatusNotFound:
		status = "NOT_FOUND"
	case http.StatusTooManyRequests:
		status = "RESOURCE_EXHAUSTED"
	case statusClientClosedRequest:
		status = "CANCELLED"
	case http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout:
		status = "UNAVAILABLE"
	}
	writeJSON(w, code, map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": msg,
			"status":  status,
		},
	})
}

func newRequestID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "req_" + hex.EncodeToString(b[:])
}

// defaultFallbackStatuses are the transient upstream outcomes the gateway has
// always failed over on when no explicit routing.fallbackOnStatuses is set.
var defaultFallbackStatuses = map[int]bool{
	http.StatusRequestTimeout:  true,
	http.StatusTooManyRequests: true,
}

// maxPayloadErrorAttempts bounds how many targets a request-level failure may
// visit. One alternative endpoint is worth trying (a provider-specific rejection
// is not necessarily shared); beyond that the prompt itself is the problem and
// every extra attempt only burns quota and trips breakers.
const maxPayloadErrorAttempts = 2

// isPayloadErrorClass reports whether the failure is a property of the request
// rather than of the provider that rejected it.
func isPayloadErrorClass(c ErrorClass) bool {
	return c == ClassBadRequest || c == ClassThoughtSig || c == ClassToolProto
}

// redactedError wraps an upstream error with a secret-redacted message while
// preserving sentinel errors for errors.Is/As unwrapping.
type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.cause }

// providerEndpointKey collapses every key, account and model served by the same
// endpoint+protocol (preserving host:port) into one identity, so a request-level
// failure skips the rest of that endpoint in a single decision instead of once per alias.
func providerEndpointKey(p config.ProviderConfig) string {
	host := strings.TrimSpace(p.BaseURL)
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = strings.ToLower(u.Host)
	}
	return p.API + "|" + host
}

// isGoogleOpenAICompatBase reports whether baseURL is the vendor endpoint whose
// OpenAI-compatible surface re-reads tool-call thought signatures from the
// non-standard extra_content.google.thought_signature field. Other
// OpenAI-compatible endpoints reject that field, so it stays off by default.
func isGoogleOpenAICompatBase(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "generativelanguage.googleapis.com")
}

// shouldFallbackOnStatus reports whether the current attempt may continue to
// the next fallback target. Transport errors (0), 5xx, default transient statuses
// (408, 429), and context-budget overflows always continue; configured
// routing.fallbackOnStatuses extends those defaults.
func shouldFallbackOnStatus(routing config.RoutingConfig, statusCode int, callErr error) bool {
	_, _, isCtxOverflow, _ := classifyUpstreamError(statusCode, callErr)
	return shouldFallbackStatus(routing, statusCode, callErr, isCtxOverflow)
}

func shouldFallbackStatus(routing config.RoutingConfig, statusCode int, callErr error, isCtxOverflow bool) bool {
	// A canceled client or an expired deadline is terminal: every remaining
	// target would fail the same way and only burn breakers.
	if errors.Is(callErr, context.Canceled) || statusCode == statusClientClosedRequest {
		return false
	}
	// Context overflow must fail over even when the operator did not list 400 as
	// fallback-worthy: the next model may hold the prompt. Moderation refusals
	// remain governed by routing.fallbackOnStatuses while staying breaker-neutral.
	if isCtxOverflow || errors.Is(callErr, protocol.ErrContextBudgetExceeded) {
		return true
	}
	if statusCode == 0 || statusCode >= 500 {
		return true
	}
	if statusCode < 400 {
		return false
	}
	if defaultFallbackStatuses[statusCode] {
		return true
	}
	if len(routing.FallbackOnStatuses) == 0 {
		return false
	}
	for _, token := range routing.FallbackOnStatuses {
		switch token {
		case "any":
			return true
		case "4xx":
			if statusCode >= 400 && statusCode <= 499 {
				return true
			}
		case "5xx":
			if statusCode >= 500 && statusCode <= 599 {
				return true
			}
		default:
			if code, err := strconv.Atoi(token); err == nil && code == statusCode {
				return true
			}
		}
	}
	return false
}
