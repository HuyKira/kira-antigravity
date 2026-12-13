package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	// DefaultKiraBaseURL is the OpenAI-compatible base for the Kira AI API.
	DefaultKiraBaseURL = "https://kiraai.vn/api/v1"
	// DefaultKiraProviderID is the single provider this plugin manages.
	DefaultKiraProviderID = "kira"
	// KiraModelsURL lists every model Kira AI serves, including non-text ones.
	KiraModelsURL = "https://kiraai.vn/api/v1/models"
)

// KiraModel is one entry of the public Kira AI model catalog.
type KiraModel struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Status      string   `json:"status"`
	InputTypes  []string `json:"input_types"`
	InputLimit  int      `json:"input_limit"`
	OutputLimit int      `json:"output_limit"`
	Group       string   `json:"group"`
	Tags        []string `json:"tags"`
	Description string   `json:"description"`
	IconURL     string   `json:"icon_url"`
	IconSVG     string   `json:"icon_svg"`
}

// IsTextChat reports whether the catalog entry is a text chat model that the
// Antigravity picker can use. Image, video and audio models are not exposed.
func (m KiraModel) IsTextChat() bool {
	if !strings.EqualFold(strings.TrimSpace(m.Type), "chat") {
		return false
	}
	if m.Status != "" && !strings.EqualFold(m.Status, "active") {
		return false
	}
	for _, in := range m.InputTypes {
		if strings.EqualFold(strings.TrimSpace(in), "text") {
			return true
		}
	}
	return len(m.InputTypes) == 0
}

// DefaultKiraThinking returns the default thinking effort configuration for
// Kira chat models: enabled with 4 levels and "high" as the default.
func DefaultKiraThinking() ThinkingConfig {
	return ThinkingConfig{
		Mode:         "enabled",
		Efforts:      []string{"low", "medium", "high", "xhigh"},
		DefaultLevel: "high",
	}
}

// ToModelConfig converts a catalog entry into the gateway's model shape. The
// API's input_limit is the context window and output_limit the max output, used
// verbatim so Studio shows what Kira advertises.
func (m KiraModel) ToModelConfig() ModelConfig {
	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = m.ID
	}
	inputs := normalizeInputs(m.InputTypes)
	ctx := m.InputLimit
	if ctx <= 0 {
		ctx = 128000
	}
	maxOut := m.OutputLimit
	if maxOut <= 0 {
		maxOut = 32768
	}
	return ModelConfig{
		ID:            m.ID,
		Alias:         SanitizeModelAlias(m.ID),
		Name:          name,
		IconSVG:       SanitizeKiraIconSVG(m.IconSVG),
		IconURL:       NormalizeKiraIconURL(m.IconURL),
		Enabled:       true,
		Inputs:        inputs,
		Reasoning:     true,
		ContextWindow: ctx,
		MaxTokens:     maxOut,
		DefaultMaxOut: maxOut,
		SupportsTools: true,
		Thinking:      DefaultKiraThinking(),
	}
}

// NormalizeKiraIconURL turns protocol-relative ("//kiraai.vn/...") and
// root-relative ("/files/...") catalog icon links into HTTPS URLs, upgrading
// plain http://kiraai.vn/ links and dropping any non-HTTPS scheme.
func NormalizeKiraIconURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(s, "//"):
		s = "https:" + s
	case strings.HasPrefix(s, "/"):
		s = "https://kiraai.vn" + s
	case strings.HasPrefix(strings.ToLower(s), "http://kiraai.vn/"):
		s = "https://kiraai.vn/" + s[len("http://kiraai.vn/"):]
	}
	lower := strings.ToLower(s)
	if !strings.HasPrefix(lower, "https://") {
		return ""
	}
	if strings.ContainsAny(s, " \t\r\n\"'<>") {
		return ""
	}
	return s
}

// SanitizeKiraIconSVG keeps only self-contained inline <svg>...</svg> markup
// from the Kira catalog and rejects payloads carrying scriptable constructs.
func SanitizeKiraIconSVG(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 32*1024 {
		return ""
	}
	lower := strings.ToLower(s)
	if !strings.HasPrefix(lower, "<svg") || !strings.HasSuffix(lower, "</svg>") {
		return ""
	}
	for _, bad := range []string{"<script", "<foreignobject", "<iframe", "<object", "<embed", "javascript:", "vbscript:"} {
		if strings.Contains(lower, bad) {
			return ""
		}
	}
	return s
}

func normalizeInputs(raw []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, in := range raw {
		v := strings.ToLower(strings.TrimSpace(in))
		switch v {
		case "text", "image", "video", "pdf", "audio":
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	if len(out) == 0 {
		out = []string{"text"}
	}
	return out
}

// FetchKiraCatalog downloads and parses the public Kira model list. The API key
// is optional: the endpoint is public, but sending it keeps per-key catalogs
// consistent if Kira ever personalizes the result.
func FetchKiraCatalog(ctx context.Context, client *http.Client, apiKey string) ([]KiraModel, error) {
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, KiraModelsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch Kira models: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read Kira models: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("Kira models endpoint returned HTTP %d: %s", resp.StatusCode, truncateText(string(body), 200))
	}
	var doc struct {
		Data []KiraModel `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("parse Kira models: %w", err)
	}
	if len(doc.Data) == 0 {
		return nil, errors.New("Kira models endpoint returned an empty catalog")
	}
	return doc.Data, nil
}

// FetchKiraTextModels returns only the text chat models, ready to be saved.
func FetchKiraTextModels(ctx context.Context, client *http.Client, apiKey string) ([]ModelConfig, error) {
	catalog, err := FetchKiraCatalog(ctx, client, apiKey)
	if err != nil {
		return nil, err
	}
	out := make([]ModelConfig, 0, len(catalog))
	for _, m := range catalog {
		if !m.IsTextChat() {
			continue
		}
		out = append(out, m.ToModelConfig())
	}
	if len(out) == 0 {
		return nil, errors.New("Kira returned no text chat models")
	}
	return out, nil
}

// NewKiraProvider builds the built-in Kira provider. The API key is optional at
// construction time so a fresh vault can be saved before the user pastes one.
func NewKiraProvider(apiKey string, models []ModelConfig) ProviderConfig {
	return ProviderConfig{
		ID:       DefaultKiraProviderID,
		Name:     "Kira AI",
		Enabled:  strings.TrimSpace(apiKey) != "",
		API:      "openai-compatible",
		BaseURL:  DefaultKiraBaseURL,
		AuthType: "bearer",
		APIKey:   NewSecret(strings.TrimSpace(apiKey)),
		Source:   "kira",
		Models:   models,
	}
}

// FindKiraProvider returns the index of the Kira provider, or -1.
func FindKiraProvider(cfg Config) int {
	for i := range cfg.Providers {
		if strings.EqualFold(cfg.Providers[i].ID, DefaultKiraProviderID) {
			return i
		}
	}
	return -1
}

// EnsureKiraProvider guarantees the config holds exactly one provider: Kira.
// Older vaults (or hand-edited ones) with foreign providers are normalized so
// the gateway never tries to reach an endpoint this plugin does not manage.
func EnsureKiraProvider(cfg *Config) {
	if cfg == nil {
		return
	}
	var existing *ProviderConfig
	for i := range cfg.Providers {
		if strings.EqualFold(cfg.Providers[i].ID, DefaultKiraProviderID) {
			p := cfg.Providers[i]
			existing = &p
			break
		}
	}
	if existing == nil {
		existing = &ProviderConfig{
			ID:       DefaultKiraProviderID,
			Name:     "Kira AI",
			Enabled:  false,
			API:      "openai-compatible",
			BaseURL:  DefaultKiraBaseURL,
			AuthType: "bearer",
			Source:   "kira",
		}
	}
	if strings.TrimSpace(existing.BaseURL) == "" {
		existing.BaseURL = DefaultKiraBaseURL
	}
	if existing.API == "" {
		existing.API = "openai-compatible"
	}
	if existing.AuthType == "" {
		existing.AuthType = "bearer"
	}
	if existing.Name == "" {
		existing.Name = "Kira AI"
	}
	// A provider seeded from scratch starts disabled: an enabled provider with
	// no credential fails validation. Anything already saved keeps its state so
	// a genuinely bad edit (enabled, key removed) is still reported.
	cfg.Providers = []ProviderConfig{*existing}
}

// MergeKiraModels keeps the user's enabled flags while refreshing the catalog
// fields (context window, max output, display name) from the upstream list.
func MergeKiraModels(fetched []ModelConfig, existing []ModelConfig) []ModelConfig {
	byID := make(map[string]ModelConfig, len(existing))
	for _, m := range existing {
		byID[m.ID] = m
	}
	out := make([]ModelConfig, 0, len(fetched))
	for _, m := range fetched {
		if prev, ok := byID[m.ID]; ok {
			// Keep the user's choice, refresh the metadata from Kira.
			m.Enabled = prev.Enabled
			// Preserve explicit thinking configuration; legacy entries created
			// before thinking was enabled by default (reasoning=false with no
			// efforts/defaultLevel) upgrade cleanly to DefaultKiraThinking().
			if prev.Reasoning || len(prev.Thinking.Efforts) > 0 || strings.TrimSpace(prev.Thinking.DefaultLevel) != "" || prev.Thinking.BudgetTokens > 0 {
				m.Reasoning = prev.Reasoning
				m.Thinking = ThinkingConfig{
					Mode:         prev.Thinking.Mode,
					Efforts:      append([]string(nil), prev.Thinking.Efforts...),
					DefaultLevel: prev.Thinking.DefaultLevel,
					BudgetTokens: prev.Thinking.BudgetTokens,
				}
			}
			// Respect an explicit per-model max output override.
			if prev.MaxTokens > 0 && prev.MaxTokens != m.MaxTokens && prev.DefaultMaxOut == prev.MaxTokens {
				m.MaxTokens = prev.MaxTokens
				m.DefaultMaxOut = prev.MaxTokens
			}
			if prev.ContextWindow > 0 && prev.ContextWindow != m.ContextWindow {
				m.ContextWindow = prev.ContextWindow
			}
		}
		out = append(out, m)
	}
	return out
}

func truncateText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
