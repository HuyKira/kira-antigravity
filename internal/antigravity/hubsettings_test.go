package antigravity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"kira-antigravity/internal/config"
)

func readCustomModels(t *testing.T, path string) (map[string]any, []map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var out []map[string]any
	cmc, _ := doc["customModelsConfig"].(map[string]any)
	arr, _ := cmc["customModels"].([]any)
	for _, item := range arr {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return doc, out
}

func TestDefaultHubSettingsPathUnderHome(t *testing.T) {
	home := t.TempDir()
	// os.UserHomeDir reads HOME on Linux/macOS and USERPROFILE on Windows.
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	want := filepath.Join(home, ".gemini", "antigravity", "settings.json")
	if got := DefaultHubSettingsPath(); got != want {
		t.Fatalf("DefaultHubSettingsPath() = %q, want %q", got, want)
	}
	cfg := config.DefaultConfig()
	if got := ResolveHubSettingsPath(cfg); got != want {
		t.Fatalf("ResolveHubSettingsPath(default) = %q, want %q", got, want)
	}
	cfg.Antigravity.HubSettingsPath = filepath.Join(home, "custom.json")
	if got := ResolveHubSettingsPath(cfg); got != cfg.Antigravity.HubSettingsPath {
		t.Fatalf("ResolveHubSettingsPath(override) = %q, want %q", got, cfg.Antigravity.HubSettingsPath)
	}
	// The CLI file stays a separate surface.
	if DefaultSettingsPath() == want {
		t.Fatal("hub and CLI settings paths must differ")
	}
}

func TestApplyAndRemoveSyncManagesHubSettings(t *testing.T) {
	_, cfg := isolateSyncEnv(t)
	t.Setenv("ZDOTDIR", "")
	hubPath := cfg.Antigravity.HubSettingsPath
	original := `{
  "theme": "dark",
  "customModelsConfig": {
    "customModels": [
      {"modelName": "gemini-api://https://example.invalid/models/mine", "label": "Mine"},
      {"modelName": "gemini-api://http://127.0.0.1:24181/models/stale", "label": "Stale"}
    ]
  }
}`
	if err := os.WriteFile(hubPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	addModel(&cfg, "alpha")

	st, err := ApplySync(cfg)
	if err != nil {
		t.Fatalf("ApplySync: %v", err)
	}
	if !st.SettingsChanged {
		t.Fatal("ApplySync should report a change")
	}
	if st.Hub.SettingsPath != hubPath || !st.Hub.SettingsExists || !st.Hub.InSync || !st.Hub.BackupExists {
		t.Fatalf("hub status = %+v", st.Hub)
	}
	if len(st.Hub.SyncedKeys) != 1 || st.Hub.SyncedKeys[0] != "alpha model" {
		t.Fatalf("hub synced keys = %v", st.Hub.SyncedKeys)
	}
	if bak, err := os.ReadFile(hubPath + ".kira-antigravity.bak"); err != nil || string(bak) != original {
		t.Fatalf("hub backup = %q, %v", bak, err)
	}

	doc, models := readCustomModels(t, hubPath)
	if doc["theme"] != "dark" {
		t.Fatalf("unrelated hub key lost: %v", doc)
	}
	names := map[string]bool{}
	for _, m := range models {
		names[m["modelName"].(string)] = true
	}
	want := "gemini-api://http://127.0.0.1:24181/models/alpha-model"
	if !names[want] || !names["gemini-api://https://example.invalid/models/mine"] || names["gemini-api://http://127.0.0.1:24181/models/stale"] || len(names) != 2 {
		t.Fatalf("hub models = %v", names)
	}

	// The CLI file gets the same entries.
	_, cliModels := readCustomModels(t, cfg.Antigravity.SettingsPath)
	if len(cliModels) != 1 || cliModels[0]["modelName"] != want {
		t.Fatalf("cli models = %v", cliModels)
	}

	// Re-applying the same config is byte-stable for the hub.
	st, err = ApplySync(cfg)
	if err != nil {
		t.Fatalf("second ApplySync: %v", err)
	}
	if st.SettingsChanged {
		t.Fatal("second ApplySync should be a no-op")
	}

	// A missing hub entry makes the whole sync report not-in-sync.
	if err := os.WriteFile(hubPath, []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st = GetSyncStatus(cfg)
	if st.Hub.InSync || st.InSync || len(st.Hub.PendingKeys) != 1 {
		t.Fatalf("status after hub drift: inSync=%v hub=%+v", st.InSync, st.Hub)
	}
	if _, err := ApplySync(cfg); err != nil {
		t.Fatalf("ApplySync after drift: %v", err)
	}

	if _, err := RemoveSync(cfg); err != nil {
		t.Fatalf("RemoveSync: %v", err)
	}
	doc, models = readCustomModels(t, hubPath)
	if doc["theme"] != "dark" {
		t.Fatalf("unrelated hub key lost on remove: %v", doc)
	}
	if len(models) != 0 {
		t.Fatalf("hub models after remove = %v", models)
	}
	if _, ok := doc["customModelsConfig"]; ok {
		t.Fatalf("empty customModelsConfig should be dropped: %v", doc)
	}
}

func TestApplySyncDoesNotCreateHubSettingsWithoutModels(t *testing.T) {
	_, cfg := isolateSyncEnv(t)
	t.Setenv("ZDOTDIR", "")
	hubPath := cfg.Antigravity.HubSettingsPath

	st, err := ApplySync(cfg)
	if err != nil {
		t.Fatalf("ApplySync: %v", err)
	}
	if _, err := os.Stat(hubPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hub settings created without models: %v", err)
	}
	if st.Hub.SettingsExists || st.Hub.InSync {
		t.Fatalf("hub status = %+v", st.Hub)
	}

	// Disabling every model strips only kira-antigravity entries from an existing file.
	addModel(&cfg, "alpha")
	if _, err := ApplySync(cfg); err != nil {
		t.Fatalf("ApplySync with model: %v", err)
	}
	cfg.Providers[0].Enabled = false
	if _, err := ApplySync(cfg); err != nil {
		t.Fatalf("ApplySync after disable: %v", err)
	}
	_, models := readCustomModels(t, hubPath)
	if len(models) != 0 {
		t.Fatalf("hub models after disabling = %v", models)
	}
}

func TestRemoveSyncLeavesMissingHubSettingsAlone(t *testing.T) {
	_, cfg := isolateSyncEnv(t)
	t.Setenv("ZDOTDIR", "")
	if _, err := RemoveSync(cfg); err != nil {
		t.Fatalf("RemoveSync: %v", err)
	}
	if _, err := os.Stat(cfg.Antigravity.HubSettingsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RemoveSync created hub settings: %v", err)
	}
}
