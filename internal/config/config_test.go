package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func sampleProviders() []ProviderConfig {
	return []ProviderConfig{{
		ID:       DefaultKiraProviderID,
		Name:     "Kira AI",
		Enabled:  true,
		API:      "openai-compatible",
		BaseURL:  DefaultKiraBaseURL,
		AuthType: "bearer",
		APIKey:   NewSecret("sk-test-kira-secret-123456"),
		Source:   "kira",
		Models: []ModelConfig{{
			ID: "kira-3.5-flash", Alias: "kira-3.5-flash", Name: "Kira 3.5 Flash",
			Enabled: true, Inputs: []string{"text"}, SupportsTools: true,
			ContextWindow: 128000, MaxTokens: 65536, DefaultMaxOut: 65536,
			Thinking: ThinkingConfig{Mode: "off"},
		}},
	}}
}

func TestAutoConfigureSmartRouting(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Providers = sampleProviders()
	AutoConfigureSmartRouting(&cfg)
	for _, key := range []string{"flash", "flash_lite", "pro"} {
		if got := cfg.Routing.TierMap[key]; got != "kira/kira-3.5-flash" {
			t.Fatalf("tier %s -> %q, want the single enabled Kira model", key, got)
		}
	}
	if cfg.Routing.MultimodalModel != "kira/kira-3.5-flash" {
		t.Fatalf("multimodal -> %q", cfg.Routing.MultimodalModel)
	}
	if cfg.Routing.BackgroundModel != "kira/kira-3.5-flash" {
		t.Fatalf("background -> %q", cfg.Routing.BackgroundModel)
	}
	if len(cfg.Routing.FallbackOrder) != 1 || cfg.Routing.FallbackOrder[0] != "kira/kira-3.5-flash" {
		t.Fatalf("fallback order = %v", cfg.Routing.FallbackOrder)
	}
}

func TestSecretRedactionAndVaultRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	store, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	cfg := store.Get()
	cfg.Providers = sampleProviders()
	AutoConfigureSmartRouting(&cfg)
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Verify standard JSON marshaling never leaks raw secrets
	publicJSON, err := json.Marshal(store.Get())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(publicJSON), "sk-test-kira-secret-123456") {
		t.Fatalf("raw secret leaked in public JSON: %s", string(publicJSON))
	}

	// Verify UpdateFromAPI preserves stored secret when UI sends masked placeholder
	incoming := store.Get()
	incoming.Providers[0].APIKey = NewSecret(incoming.Providers[0].APIKey.Masked())
	updated, err := store.UpdateFromAPI(incoming)
	if err != nil {
		t.Fatalf("UpdateFromAPI: %v", err)
	}
	if updated.Providers[0].APIKey.Expose() != "sk-test-kira-secret-123456" {
		t.Fatalf("secret was lost during masked UI update")
	}

	// Verify file permissions are 0600 on Unix (Windows has no POSIX mode bits;
	// vault protection there relies on the user-profile ACL).
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", info.Mode().Perm())
	}
}

func TestSSRFValidation(t *testing.T) {
	if err := ValidateUpstreamURL("https://api.minimax.example.com", false); err != nil {
		t.Fatalf("expected valid https url: %v", err)
	}
	if err := ValidateUpstreamURL("http://127.0.0.1:8080", false); err != nil {
		t.Fatalf("expected valid localhost url: %v", err)
	}
	if err := ValidateUpstreamURL("http://192.168.1.50:8080", false); err == nil {
		t.Fatalf("expected LAN http url to be rejected when allowInsecureLan=false")
	}
	if err := ValidateUpstreamURL("http://192.168.1.50:8080", true); err != nil {
		t.Fatalf("expected LAN http url allowed when opt-in enabled: %v", err)
	}
	if err := ValidateUpstreamURL("https://169.254.169.254/latest/meta-data", true); err == nil {
		t.Fatalf("expected metadata endpoint to be blocked")
	}
	if err := ValidateListenHost("0.0.0.0"); err == nil {
		t.Fatalf("expected 0.0.0.0 bind to be rejected")
	}
}

func TestStoreLoadValidatesAndCustomHeadersMasked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	// Hand-edited 0.0.0.0 host must be rejected on Store.Load()
	badJSON := `{"schemaVersion":1,"server":{"host":"0.0.0.0","port":24180}}`
	if err := os.WriteFile(path, []byte(badJSON), 0o600); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	if _, err := NewStore(path); err == nil {
		t.Fatalf("expected NewStore to reject hand-edited 0.0.0.0 host")
	}

	// CustomHeaders masked on JSON marshal and preserved across UpdateFromAPI
	path2 := filepath.Join(dir, "config2.json")
	store, err := NewStore(path2)
	if err != nil {
		t.Fatalf("NewStore2: %v", err)
	}
	cfg := store.Get()
	cfg.Providers = []ProviderConfig{{
		ID:            DefaultKiraProviderID,
		Name:          "Kira AI",
		Enabled:       true,
		API:           "openai-compatible",
		BaseURL:       DefaultKiraBaseURL,
		AuthType:      "bearer",
		APIKey:        NewSecret("sk-real-secret-9999"),
		CustomHeaders: map[string]string{"X-Gateway": "gw-secret-value-8888"},
		Models:        []ModelConfig{{ID: "m1", Alias: "m1", Enabled: true}},
	}}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	pub, _ := json.Marshal(store.Get())
	if strings.Contains(string(pub), "gw-secret-value-8888") {
		t.Fatalf("CustomHeaders raw value leaked in public JSON: %s", string(pub))
	}

	incoming := store.Get()
	incoming.Providers[0].APIKey = NewSecret(incoming.Providers[0].APIKey.Masked())
	incoming.Providers[0].CustomHeaders["X-Gateway"] = NewSecret("gw-secret-value-8888").Masked()
	updated, err := store.UpdateFromAPI(incoming)
	if err != nil {
		t.Fatalf("UpdateFromAPI: %v", err)
	}
	if updated.Providers[0].CustomHeaders["X-Gateway"] != "gw-secret-value-8888" {
		t.Fatalf("expected CustomHeaders secret preserved, got %q", updated.Providers[0].CustomHeaders["X-Gateway"])
	}

	// New provider cannot persist masked placeholder as key
	incoming.Providers = append(incoming.Providers, ProviderConfig{
		ID:       "p2",
		Enabled:  true,
		BaseURL:  DefaultKiraBaseURL,
		AuthType: "bearer",
		APIKey:   NewSecret("sk-a••••9f2e"),
		Models:   []ModelConfig{{ID: "m2", Alias: "m2", Enabled: true}},
	})
	if _, err := store.UpdateFromAPI(incoming); err == nil {
		t.Fatalf("expected masked placeholder for new provider to be rejected")
	}

	// Generic provider API dialect aliases must normalize cleanly
	if got := NormalizeAPIType("openai-completions"); got != "openai-compatible" {
		t.Fatalf("expected openai-completions -> openai-compatible, got %q", got)
	}
	if got := NormalizeAPIType("chat-completions"); got != "openai-compatible" {
		t.Fatalf("expected chat-completions -> openai-compatible, got %q", got)
	}
}

func TestLegacyProvidersCollapseToKiraOnLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	legacyJSON := `{
  "schemaVersion": 1,
  "server": {"host": "127.0.0.1", "port": 24180},
  "providers": [
    {
      "id": "minimax",
      "name": "Minimax",
      "enabled": true,
      "api": "anthropic-messages",
      "baseUrl": "https://api.minimax.example.com",
      "auth": "apiKey",
      "apiKey": "sk-legacy-secret-123456",
      "source": "omp",
      "models": [
        {"id": "MiniMax-M3.1-Flash", "alias": "minimax-m3.1-flash", "enabled": true, "tags": ["omp"]}
      ]
    },
    {
      "id": "ollama",
      "name": "Ollama",
      "enabled": true,
      "api": "openai-compatible",
      "baseUrl": "http://127.0.0.1:11434/v1",
      "auth": "none",
      "source": "local",
      "models": [{"id": "llama3.3", "alias": "llama3.3", "enabled": true}]
    }
  ]
}`
	if err := os.WriteFile(path, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}

	store, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cfg := store.Get()
	// This plugin only manages Kira, so a vault with foreign providers is
	// normalized down to a single disabled Kira provider (no key saved yet).
	if len(cfg.Providers) != 1 || cfg.Providers[0].ID != DefaultKiraProviderID {
		t.Fatalf("expected a single Kira provider, got %+v", cfg.Providers)
	}
	if cfg.Providers[0].Enabled {
		t.Fatal("Kira provider without a key must stay disabled")
	}
}

func TestSubagentRoutesRoundTripNormalizeAndClone(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Routing.SubagentRoutes == nil {
		t.Fatal("DefaultConfig must initialize subagentRoutes")
	}
	cfg.Routing.SubagentRoutes = map[string]SubagentRouteConfig{
		" Browser ":       {Model: "qwen/qwen4-max", Effort: " XHIGH "},
		"image-generator": {Effort: "Max"},
		"run_workflow":    {Effort: "Medium"},
	}
	if err := ValidateConfig(&cfg); err != nil {
		t.Fatalf("ValidateConfig: %v", err)
	}
	if got := cfg.Routing.SubagentRoutes["browser"]; got.Model != "qwen/qwen4-max" || got.Effort != "xhigh" {
		t.Fatalf("route key/effort not normalized: %+v", got)
	}
	if got := cfg.Routing.SubagentRoutes["image-generator"].Effort; got != "max" {
		t.Fatalf("effort not normalized: %q", got)
	}
	if got := cfg.Routing.SubagentRoutes["run-workflow"].Effort; got != "medium" {
		t.Fatalf("underscore mode key was not canonicalized: %q", got)
	}
	if _, ok := cfg.Routing.SubagentRoutes[" Browser "]; ok {
		t.Fatal("unnormalized route key remained")
	}

	clone := cloneConfig(cfg)
	clone.Routing.SubagentRoutes["browser"] = SubagentRouteConfig{Model: "changed/model"}
	if got := cfg.Routing.SubagentRoutes["browser"].Model; got != "qwen/qwen4-max" {
		t.Fatalf("clone shares subagent route map with source: %q", got)
	}

	path := filepath.Join(t.TempDir(), "config.json")
	store, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.Get().Routing.SubagentRoutes["browser"]; got.Model != "qwen/qwen4-max" || got.Effort != "xhigh" {
		t.Fatalf("subagent route did not round-trip: %+v", got)
	}
}

func TestSubagentRoutesPreserveUnknownModesAcrossSaveLoadSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	store, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cfg := store.Get()
	cfg.Routing.SubagentRoutes = map[string]SubagentRouteConfig{
		"future_mode":    {},
		"legacy":         {Model: "openai/m2", Effort: "low"},
		"unknown_custom": {Model: "x/y", Effort: "experimental"},
		" Run_Workflow ": {Effort: " Medium "},
		"custom":         {Effort: "High"},
		"research":       {},
	}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	loaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("first Load: %v", err)
	}
	routes := loaded.Get().Routing.SubagentRoutes
	if got, ok := routes["future_mode"]; !ok || got != (SubagentRouteConfig{}) {
		t.Fatalf("empty unknown route was not preserved: %#v", routes)
	}
	if got := routes["legacy"]; got != (SubagentRouteConfig{Model: "openai/m2", Effort: "low"}) {
		t.Fatalf("legacy route changed: %+v", got)
	}
	if got := routes["unknown_custom"]; got != (SubagentRouteConfig{Model: "x/y", Effort: "experimental"}) {
		t.Fatalf("unknown route value changed: %+v", got)
	}
	if got := routes["run-workflow"].Effort; got != "medium" {
		t.Fatalf("known alias was not normalized: %q", got)
	}
	if got := routes["self"].Effort; got != "high" {
		t.Fatalf("custom alias was not normalized to self: %q", got)
	}
	if _, ok := routes["research"]; ok {
		t.Fatal("empty known route should be pruned")
	}
	if err := loaded.Save(loaded.Get()); err != nil {
		t.Fatalf("second Save: %v", err)
	}
	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	routes = reloaded.Get().Routing.SubagentRoutes
	if got, ok := routes["future_mode"]; !ok || got != (SubagentRouteConfig{}) {
		t.Fatalf("empty unknown route did not survive Save → Load → Save: %#v", routes)
	}
	if routes["legacy"] != (SubagentRouteConfig{Model: "openai/m2", Effort: "low"}) || routes["unknown_custom"] != (SubagentRouteConfig{Model: "x/y", Effort: "experimental"}) {
		t.Fatalf("unknown routes did not survive Save → Load → Save: %#v", routes)
	}
}

func TestSubagentRoutingEnabledDefaultsAndClones(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.Routing.SubagentRoutingActive() {
		t.Fatal("subagent routing must be enabled by default")
	}
	if cfg.Routing.SubagentRoutingEnabled == nil {
		t.Fatal("default config should persist an explicit enabled state")
	}

	disabled := false
	cfg.Routing.SubagentRoutingEnabled = &disabled
	clone := cloneConfig(cfg)
	if clone.Routing.SubagentRoutingEnabled == nil || *clone.Routing.SubagentRoutingEnabled {
		t.Fatal("clone did not preserve the disabled state")
	}
	*clone.Routing.SubagentRoutingEnabled = true
	if *cfg.Routing.SubagentRoutingEnabled {
		t.Fatal("clone shares subagent enabled pointer with original")
	}

	path := filepath.Join(t.TempDir(), "config.json")
	store, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.Get().Routing.SubagentRoutingActive() {
		t.Fatal("explicit disabled state did not survive reload")
	}
}

func TestValidateConfigRejectsSubagentModeAliasesThatNormalizeToDuplicates(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Routing.SubagentRoutes = map[string]SubagentRouteConfig{
		"run_workflow": {Effort: "high"},
		"run-workflow": {Effort: "low"},
	}
	if err := ValidateConfig(&cfg); err == nil {
		t.Fatal("expected duplicate hyphen/underscore subagent modes to be rejected")
	}
}

func TestValidateConfigRejectsEmptySubagentAliasesThatNormalizeToDuplicates(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Routing.SubagentRoutes = map[string]SubagentRouteConfig{
		"run_workflow": {},
		"run-workflow": {},
	}
	if err := ValidateConfig(&cfg); err == nil {
		t.Fatal("expected empty known aliases to be rejected as duplicate modes")
	}
}

func TestValidateConfigRejectsCustomAndSelfSubagentAliases(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Routing.SubagentRoutes = map[string]SubagentRouteConfig{
		"custom": {Effort: "high"},
		"self":   {Effort: "low"},
	}
	if err := ValidateConfig(&cfg); err == nil {
		t.Fatal("expected custom and self aliases to be rejected as duplicate modes")
	}
}

func TestValidateConfigSupportsUltraAndRejectsUnsupportedSubagentEffort(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Routing.SubagentRoutes = map[string]SubagentRouteConfig{"research": {Effort: "ultra"}}
	if err := ValidateConfig(&cfg); err != nil {
		t.Fatalf("expected subagent effort %q to be supported: %v", "ultra", err)
	}
	for _, effort := range []string{"unbounded", "turbo"} {
		cfg := DefaultConfig()
		cfg.Routing.SubagentRoutes = map[string]SubagentRouteConfig{"research": {Effort: effort}}
		if err := ValidateConfig(&cfg); err == nil {
			t.Errorf("expected subagent effort %q to be rejected", effort)
		}
	}
}

func TestSubagentUnsupportedEffortLoadsButCannotBeSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{"routing":{"subagentRoutes":{"research":{"model":"p/m","effort":"turbo"}}}}`)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Get()
	if got := cfg.Routing.SubagentRoutes["research"]; got.Effort != "turbo" || got.Model != "p/m" {
		t.Fatalf("stored route disappeared or changed: %+v", got)
	}
	if err := store.Save(cfg); err == nil {
		t.Fatal("unsupported known effort was accepted on save")
	}
	cfg.Routing.SubagentRoutes["research"] = SubagentRouteConfig{Model: "p/m", Effort: "ultra"}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("corrected config could not be saved: %v", err)
	}
}

func TestStoreReloadNotifiesListenersAndSerializes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"server":{"port":8787}}`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	var gotPorts []int
	store.OnChange(func(cfg Config) {
		gotPorts = append(gotPorts, cfg.Server.Port)
	})

	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	if len(gotPorts) != 0 {
		t.Fatalf("Load() should not notify listeners, got %v", gotPorts)
	}

	if err := os.WriteFile(path, []byte(`{"server":{"port":9090}}`), 0600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := store.Reload()
	if err != nil {
		t.Fatalf("Reload() = %v", err)
	}
	if reloaded.Server.Port != 9090 {
		t.Fatalf("Reload().Server.Port = %d, want 9090", reloaded.Server.Port)
	}
	if len(gotPorts) != 1 || gotPorts[0] != 9090 {
		t.Fatalf("Reload() OnChange ports = %v, want [9090]", gotPorts)
	}
}

func TestLegacyPortMigratesOnceAndSurvivesExplicitChoice(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	// A schema 1 vault still stores the legacy port 24180.
	legacy := `{"schemaVersion":1,"server":{"host":"127.0.0.1","port":24180}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if got := store.Get().Server.Port; got != DefaultListenPort {
		t.Fatalf("legacy port migrated to %d, want %d", got, DefaultListenPort)
	}
	// The migration is written through so the sidecar resolves the real port.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var onDisk Config
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("decode migrated vault: %v", err)
	}
	if onDisk.Server.Port != DefaultListenPort || onDisk.SchemaVersion != CurrentSchemaVer {
		t.Fatalf("on-disk vault = port %d schema %d, want %d/%d",
			onDisk.Server.Port, onDisk.SchemaVersion, DefaultListenPort, CurrentSchemaVer)
	}

	// Now that the vault is schema 2, deliberately choosing 24180 must stick.
	cfg := store.Get()
	cfg.Server.Port = LegacyListenPort
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.Get().Server.Port; got != LegacyListenPort {
		t.Fatalf("explicit 24180 was overwritten with %d", got)
	}
}
