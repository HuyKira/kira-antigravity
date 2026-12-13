package main

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"kira-antigravity/internal/config"
)

// cliEnv isolates HOME / config dir / Antigravity settings so a CLI test never
// touches the user's real vault, plugin or settings.
func cliEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	isolateSyncCommandEnvironment(t, dir)
	return dir
}

// runCLI runs a command and returns its captured stdout, stderr and error.
func runCLI(t *testing.T, run func() error) (string, string, error) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	outFile, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	errFile, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outFile, errFile
	runErr := run()
	os.Stdout, os.Stderr = oldOut, oldErr
	read := func(f *os.File) string {
		_, _ = f.Seek(0, io.SeekStart)
		b, _ := io.ReadAll(f)
		_ = f.Close()
		return string(b)
	}
	return read(outFile), read(errFile), runErr
}

// writeVault creates an isolated config vault with fixed paths so a CLI test
// never touches the user's real settings files.
func writeVault(t *testing.T, home string, port int, mutate func(*config.Config)) string {
	t.Helper()
	cfgPath := filepath.Join(home, "config.json")
	store, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Get()
	cfg.Server.Host = "127.0.0.1"
	cfg.Server.Port = port
	cfg.Antigravity.SettingsPath = filepath.Join(home, "antigravity-settings.json")
	cfg.Antigravity.IDESettingsPath = filepath.Join(home, "ide-settings.json")
	cfg.Antigravity.HubSettingsPath = filepath.Join(home, "hub-settings.json")
	if mutate != nil {
		mutate(&cfg)
	}
	if err := store.Save(cfg); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

// kiraProviderForTests builds a Kira provider with the given model IDs.
func kiraProviderForTests(models ...string) config.ProviderConfig {
	p := config.NewKiraProvider("test-key", nil)
	for _, m := range models {
		p.Models = append(p.Models, config.ModelConfig{
			ID: m, Alias: config.SanitizeModelAlias(m), Name: m, Enabled: true,
			Inputs: []string{"text"}, SupportsTools: true, ContextWindow: 128000, MaxTokens: 32768, DefaultMaxOut: 32768,
		})
	}
	return p
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func closedGatewayPort(t *testing.T) int {
	t.Helper()
	// A port nothing listens on: bind, note it, close.
	return freePort(t)
}

func portOf(t *testing.T, url string) int {
	t.Helper()
	_, p, err := net.SplitHostPort(strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// localProvider builds a Kira-backed provider for tests that only care about a
// provider + models being present.
func localProvider(id string, models ...string) config.ProviderConfig {
	p := config.NewKiraProvider("test-key", nil)
	p.ID = id
	p.Name = id
	for _, m := range models {
		p.Models = append(p.Models, config.ModelConfig{
			ID: m, Alias: config.SanitizeModelAlias(m), Name: m, Enabled: true,
			Inputs: []string{"text"}, SupportsTools: true, ContextWindow: 128000, MaxTokens: 32768, DefaultMaxOut: 32768,
		})
	}
	return p
}
