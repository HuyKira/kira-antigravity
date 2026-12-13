package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"kira-antigravity/internal/config"
)

// TestReorderFlagsFirst pins the `key <api-key> --json` parsing behavior: the
// standard flag package stops at the first positional, so `--json` after the
// key used to be swallowed.
func TestReorderFlagsFirst(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"trailing bool", []string{"sk-1", "--json"}, []string{"--json", "sk-1"}},
		{"leading bool", []string{"--json", "sk-1"}, []string{"--json", "sk-1"}},
		{"value flag", []string{"sk-1", "--config", "/tmp/x"}, []string{"--config", "/tmp/x", "sk-1"}},
		{"equals value", []string{"sk-1", "--config=/tmp/x", "--json"}, []string{"--config=/tmp/x", "--json", "sk-1"}},
		{"terminator", []string{"--json", "--", "--not-a-flag"}, []string{"--json", "--not-a-flag"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := reorderFlagsFirst(append([]string(nil), tc.in...))
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// TestModelsEnableDisablePersists checks the toggle path end to end without any
// network: the catalog is written straight into the vault.
func TestModelsEnableDisablePersists(t *testing.T) {
	home := cliEnv(t)
	cfgPath := writeVault(t, home, 24999, func(cfg *config.Config) {
		cfg.Providers = []config.ProviderConfig{kiraProviderForTests("kira-3.5-flash", "kira-coding")}
	})

	for _, m := range []string{"kira-3.5-flash", "kira-coding"} {
		_ = m
	}
	if _, _, err := runCLI(t, func() error {
		return cmdModels([]string{"--disable", "kira-coding", "--config", cfgPath, "--json"})
	}); err != nil {
		t.Fatalf("disable: %v", err)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Providers []struct {
			Models []struct {
				ID      string `json:"id"`
				Enabled bool   `json:"enabled"`
			} `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range doc.Providers[0].Models {
		got[m.ID] = m.Enabled
	}
	if !got["kira-3.5-flash"] || got["kira-coding"] {
		t.Fatalf("unexpected enabled flags: %+v", got)
	}
}

// TestModelsRejectsUnknownID keeps typos from silently disabling everything.
func TestModelsRejectsUnknownID(t *testing.T) {
	home := cliEnv(t)
	cfgPath := writeVault(t, home, 24999, func(cfg *config.Config) {
		cfg.Providers = []config.ProviderConfig{kiraProviderForTests("kira-3.5-flash")}
	})
	_, _, err := runCLI(t, func() error {
		return cmdModels([]string{"--disable", "nope", "--config", cfgPath, "--json"})
	})
	if err == nil {
		t.Fatal("unknown model ID must fail")
	}
}

// TestKiraProviderSeededDisabled ensures a fresh vault never contains an
// enabled provider without a credential.
func TestKiraProviderSeededDisabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	store, err := config.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Get()
	if len(cfg.Providers) != 1 || cfg.Providers[0].ID != config.DefaultKiraProviderID {
		t.Fatalf("expected a single Kira provider, got %+v", cfg.Providers)
	}
	if cfg.Providers[0].Enabled {
		t.Fatal("seeded Kira provider must be disabled until a key is saved")
	}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("a fresh, keyless vault must still save: %v", err)
	}
}
