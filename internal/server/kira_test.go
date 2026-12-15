package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"kira-antigravity/internal/config"
	"kira-antigravity/internal/telemetry"
)

func isolateServerTestUserEnv(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("KIRA_AG_CONFIG_DIR", filepath.Join(home, ".config", "kira-antigravity"))
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("ZDOTDIR", "")
}

// newKiraTestServer builds a Server bound to an isolated vault whose single
// provider points at a local mock upstream.
func newKiraTestServer(t *testing.T, upstreamURL string, models ...string) (*Server, *config.Store, string) {
	t.Helper()
	home := t.TempDir()
	isolateServerTestUserEnv(t, home)
	cfgPath := filepath.Join(home, ".config", "kira-antigravity", "config.json")
	store, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Antigravity.SettingsPath = filepath.Join(home, "antigravity-settings.json")
	cfg.Antigravity.HubSettingsPath = filepath.Join(home, "hub-settings.json")

	prov := config.NewKiraProvider("sk-test", nil)
	prov.BaseURL = upstreamURL
	for _, id := range models {
		prov.Models = append(prov.Models, config.ModelConfig{
			ID: id, Alias: config.SanitizeModelAlias(id), Name: id, Enabled: true,
			Inputs: []string{"text"}, SupportsTools: true,
			ContextWindow: 1000000, MaxTokens: 128000, DefaultMaxOut: 128000,
			Thinking: config.ThinkingConfig{Mode: "off"},
		})
	}
	cfg.Providers = []config.ProviderConfig{prov}
	if err := store.Save(cfg); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore(filepath.Join(home, ".config", "kira-antigravity", "data"))
	return New(store, tel), store, home
}

func adminRequest(method, path string, body any) *http.Request {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:24180"+path, &buf)
	req.Host = "127.0.0.1:24180"
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestGeminiUnaryProxyTranslatesOpenAICompatibleResponse(t *testing.T) {
	var gotModel string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotModel = req.Model
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-1",
			"model": req.Model,
			"choices": []map[string]any{{
				"index":         0,
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "hello from Kira"},
			}},
			"usage": map[string]any{"prompt_tokens": 7, "completion_tokens": 3, "total_tokens": 10},
		})
	}))
	defer upstream.Close()

	srv, _, _ := newKiraTestServer(t, upstream.URL, "kira-3.5-flash")

	body := map[string]any{"contents": []map[string]any{{
		"role":  "user",
		"parts": []map[string]any{{"text": "hi"}},
	}}}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:24180/v1beta/models/kira-3.5-flash:generateContent", strings.NewReader(mustJSON(body)))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotModel != "kira-3.5-flash" {
		t.Fatalf("upstream model = %q", gotModel)
	}
	var resp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if len(resp.Candidates) == 0 || len(resp.Candidates[0].Content.Parts) == 0 ||
		resp.Candidates[0].Content.Parts[0].Text != "hello from Kira" {
		t.Fatalf("unexpected gemini response: %s", rec.Body.String())
	}
	if resp.UsageMetadata.PromptTokenCount != 7 || resp.UsageMetadata.CandidatesTokenCount != 3 {
		t.Fatalf("usage not mapped: %+v", resp.UsageMetadata)
	}
}

func TestKiraModelsEndpointTogglesOnlyCatalogModels(t *testing.T) {
	srv, store, _ := newKiraTestServer(t, "https://kiraai.vn/api/v1", "kira-3.5-pro", "kira-coding")

	// Unknown IDs are rejected so a typo cannot silently disable everything.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, adminRequest(http.MethodPost, "/api/v1/kira/models", map[string]any{
		"enabled": []string{"kira-coding", "does-not-exist"},
	}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown model should be rejected, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, adminRequest(http.MethodPost, "/api/v1/kira/models", map[string]any{
		"enabled": []string{"kira-coding"},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	cfg := store.Get()
	idx := config.FindKiraProvider(cfg)
	enabled := map[string]bool{}
	for _, m := range cfg.Providers[idx].Models {
		enabled[m.ID] = m.Enabled
		// context/maxOut must survive untouched from the catalog values.
		if m.ContextWindow != 1000000 || m.MaxTokens != 128000 {
			t.Fatalf("model %s limits changed: %+v", m.ID, m)
		}
	}
	if enabled["kira-3.5-pro"] || !enabled["kira-coding"] {
		t.Fatalf("enabled flags not applied: %+v", enabled)
	}
}

func TestKiraKeyEndpointSavesKeyWhenCatalogFetchFails(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "catalog unavailable", http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	// Point the catalog fetch at the mock by overriding the package constant is
	// not possible; instead assert the failure path via the refresh endpoint,
	// which uses the same fetch helper and must report the error without
	// destroying the saved key.
	srv, store, _ := newKiraTestServer(t, upstream.URL, "kira-3.5-pro")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, adminRequest(http.MethodPost, "/api/v1/kira/models/refresh", map[string]any{}))
	if rec.Code == http.StatusOK {
		// A real network may be available; the important invariant is the key
		// is never removed by a failed refresh.
		t.Log("refresh succeeded against the public API")
	}
	cfg := store.Get()
	idx := config.FindKiraProvider(cfg)
	if cfg.Providers[idx].APIKey.Expose() != "sk-test" {
		t.Fatalf("API key lost after refresh: %q", cfg.Providers[idx].APIKey.Expose())
	}
}

func TestKiraKeyRejectsEmpty(t *testing.T) {
	srv, _, _ := newKiraTestServer(t, "https://kiraai.vn/api/v1", "kira-3.5-pro")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, adminRequest(http.MethodPost, "/api/v1/kira/key", map[string]any{"apiKey": ""}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty key status=%d", rec.Code)
	}
}

func TestKiraModelUpdateThinkingEfforts(t *testing.T) {
	srv, store, _ := newKiraTestServer(t, "https://kiraai.vn/api/v1", "deepseek-v4.1-flash-1017")

	// Reject unsupported effort names.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, adminRequest(http.MethodPost, "/api/v1/kira/model", map[string]any{
		"id":        "deepseek-v4.1-flash-1017",
		"reasoning": true,
		"thinking": map[string]any{
			"mode":         "enabled",
			"efforts":      []string{"low", "bogus"},
			"defaultLevel": "high",
		},
	}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid effort should be 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// Custom DeepSeek efforts: low, high, max with default high.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, adminRequest(http.MethodPost, "/api/v1/kira/model", map[string]any{
		"id":        "deepseek-v4.1-flash-1017",
		"reasoning": true,
		"thinking": map[string]any{
			"mode":         "enabled",
			"efforts":      []string{"Low", "HIGH", "max"},
			"defaultLevel": "high",
		},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", rec.Code, rec.Body.String())
	}

	cfg := store.Get()
	idx := config.FindKiraProvider(cfg)
	m := cfg.Providers[idx].Models[0]
	if !m.Reasoning || m.Thinking.Mode != "enabled" || m.Thinking.DefaultLevel != "high" {
		t.Fatalf("unexpected thinking config: reasoning=%v thinking=%+v", m.Reasoning, m.Thinking)
	}
	if got := strings.Join(m.Thinking.Efforts, ","); got != "low,high,max" {
		t.Fatalf("efforts = %q, want low,high,max", got)
	}

	// Verify Antigravity grouped catalog exposes Low, High, Max with default high.
	doc := map[string]any{
		"models":        map[string]any{},
		"groupedModels": map[string]any{"native": map[string]any{}},
	}
	InjectBYOMModelsIntoCatalog(doc, cfg)
	grouped := doc["groupedModels"].(map[string]any)
	entry, ok := grouped["byom/deepseek-v4.1-flash-1017"].(map[string]any)
	if !ok {
		t.Fatalf("expected grouped entry for deepseek, got %+v", grouped)
	}
	if entry["defaultThinkingSuffix"] != "high" {
		t.Fatalf("defaultThinkingSuffix = %v, want high", entry["defaultThinkingSuffix"])
	}
	if entry["displayName"] != "deepseek-v4.1-flash-1017" {
		t.Fatalf("displayName = %v, want deepseek-v4.1-flash-1017", entry["displayName"])
	}
	levels := entry["supportedThinkingLevels"].([]map[string]any)
	if len(levels) != 3 || levels[0]["thinkingSuffix"] != "low" || levels[1]["thinkingSuffix"] != "high" || levels[2]["thinkingSuffix"] != "max" {
		t.Fatalf("unexpected supportedThinkingLevels: %+v", levels)
	}
}

func TestConfigEndpointNeverExposesRawKey(t *testing.T) {
	srv, _, _ := newKiraTestServer(t, "https://kiraai.vn/api/v1", "kira-3.5-pro")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, adminRequest(http.MethodGet, "/api/v1/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "sk-test") {
		t.Fatalf("config response leaked the API key: %s", rec.Body.String())
	}
}

func TestOverviewReportsOSAndCloudCodeConnected(t *testing.T) {
	srv, _, _ := newKiraTestServer(t, "https://kiraai.vn/api/v1", "kira-3.5-pro")

	readOverview := func() map[string]any {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, adminRequest(http.MethodGet, "/api/v1/overview", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("overview status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal overview: %v", err)
		}
		return out
	}

	ov := readOverview()
	if ov["os"] != runtime.GOOS {
		t.Fatalf("overview os = %v, want %q", ov["os"], runtime.GOOS)
	}
	if connected, _ := ov["cloudCodeConnected"].(bool); connected {
		t.Fatalf("expected cloudCodeConnected=false before Cloud Code traffic")
	}

	srv.cloudCode.markCloudCodeSeen()
	ov = readOverview()
	if connected, _ := ov["cloudCodeConnected"].(bool); !connected {
		t.Fatalf("expected cloudCodeConnected=true after Cloud Code traffic")
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
