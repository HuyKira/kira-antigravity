package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"kira-antigravity/internal/antigravity"
	"kira-antigravity/internal/config"
)

// notifyGatewayReload asks a running `kira-antigravity serve` to re-read config.json
// after the CLI changed it. Without this the daemon keeps its stale in-memory
// config and would overwrite the CLI's edit on the next Studio save.
// An offline gateway is a no-op (the next start reads the file); a reachable
// gateway that refuses the reload only warns, since the file is already saved.
func notifyGatewayReload(cfg config.Config) {
	base := antigravity.EndpointBase(cfg)
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(http.MethodPost, base+"/api/v1/reload", strings.NewReader("{}"))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return // gateway not running: nothing to notify
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return
	}
	if resp.StatusCode == http.StatusNotFound {
		// Something else is listening on the port (or an older binary):
		// there is no gateway to reload, so stay quiet.
		return
	}
	var payload struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &payload)
	detail := strings.TrimSpace(payload.Error)
	if detail == "" {
		detail = http.StatusText(resp.StatusCode)
	}
	fmt.Fprintf(os.Stderr, "! Config saved, but the running gateway did not reload it (HTTP %d: %s). Restart `kira-antigravity serve` to apply.\n", resp.StatusCode, detail)
}

func transferCLIError(jsonOutput bool, err error) error {
	if jsonOutput {
		printCLIErrorJSON(err.Error())
		return errSilent
	}
	return err
}

func transferJSONRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--json" || arg == "-json" || arg == "--json=true" || arg == "-json=true" {
			return true
		}
	}
	return false
}

func cmdExportConfig(args []string) error {
	fs := flag.NewFlagSet("export-config", flag.ContinueOnError)
	if transferJSONRequested(args) {
		fs.SetOutput(io.Discard)
	}
	cfgPath := fs.String("config", "", "Path to config.json vault")
	format := fs.String("format", "json", "Output format: json or base64")
	outPath := fs.String("out", "", "Write the redacted export to this file")
	jsonOut := fs.Bool("json", false, "Emit a JSON result")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return transferCLIError(transferJSONRequested(args), err)
	}
	fail := func(err error) error { return transferCLIError(*jsonOut, err) }
	if fs.NArg() != 0 {
		return fail(errors.New("unexpected positional arguments"))
	}
	store, err := config.NewStore(*cfgPath)
	if err != nil {
		return fail(err)
	}
	data, err := store.ExportRedactedConfig(*format)
	if err != nil {
		return fail(err)
	}
	if *outPath != "" {
		if info, lerr := os.Lstat(*outPath); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			return fail(errors.New("export destination must not be a symlink"))
		}
		outAbs, outErr := filepath.Abs(*outPath)
		cfgAbs, cfgErr := filepath.Abs(store.Path())
		if outErr != nil || cfgErr != nil {
			return fail(errors.New("invalid export or config path"))
		}
		samePath := func(a, b string) bool {
			if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
				return strings.EqualFold(a, b)
			}
			return a == b
		}
		cleanOut, cleanCfg := filepath.Clean(outAbs), filepath.Clean(cfgAbs)
		if samePath(cleanOut, cleanCfg) {
			return fail(errors.New("export destination must not be the config vault"))
		}
		if outInfo, err := os.Stat(outAbs); err == nil {
			if cfgInfo, err := os.Stat(cfgAbs); err == nil && os.SameFile(outInfo, cfgInfo) {
				return fail(errors.New("export destination must not be the config vault"))
			}
		}
		if err := os.WriteFile(*outPath, append(data, '\n'), 0600); err != nil {
			return fail(err)
		}
		if *jsonOut {
			b, _ := json.MarshalIndent(map[string]any{"ok": true, "format": *format, "out": *outPath}, "", "  ")
			fmt.Println(string(b))
		} else {
			fmt.Printf("Exported redacted configuration to %s\n", *outPath)
		}
		return nil
	}
	if *jsonOut {
		var payload any = json.RawMessage(data)
		if strings.EqualFold(strings.TrimSpace(*format), "base64") {
			payload = string(data)
		}
		b, _ := json.MarshalIndent(map[string]any{"ok": true, "data": payload}, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Println(string(data))
	}
	return nil
}

func cmdImportConfig(args []string) error {
	fs := flag.NewFlagSet("import-config", flag.ContinueOnError)
	if transferJSONRequested(args) {
		fs.SetOutput(io.Discard)
	}
	cfgPath := fs.String("config", "", "Path to config.json vault")
	filePath := fs.String("file", "", "Read JSON or base64 configuration from a file")
	inlineData := fs.String("data", "", "JSON or base64 configuration data")
	mode := fs.String("mode", "merge", "Import mode: merge or replace")
	syncFlag := fs.Bool("sync", false, "Apply Antigravity sync after importing")
	jsonOut := fs.Bool("json", false, "Emit a JSON result")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return transferCLIError(transferJSONRequested(args), err)
	}
	fail := func(err error) error { return transferCLIError(*jsonOut, err) }
	if fs.NArg() != 0 || (*filePath == "") == (*inlineData == "") {
		return fail(errors.New("specify exactly one of --file or --data"))
	}
	data := []byte(*inlineData)
	if *filePath != "" {
		file, err := os.Open(*filePath)
		if err != nil {
			return fail(err)
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, (2<<20)+1))
		if err != nil {
			return fail(err)
		}
	}
	store, err := config.NewStore(*cfgPath)
	if err != nil {
		return fail(err)
	}
	updated, err := store.ImportConfig(data, *mode)
	if err != nil {
		return fail(err)
	}
	notifyGatewayReload(updated)
	if *syncFlag {
		if _, err := antigravity.ApplySync(updated); err != nil {
			return fail(fmt.Errorf("configuration imported but sync failed: %w", err))
		}
	}
	if *jsonOut {
		b, _ := json.MarshalIndent(map[string]any{"ok": true, "mode": *mode, "synced": *syncFlag}, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Printf("Imported configuration (%s)\n", *mode)
	}
	return nil
}

// reorderFlagsFirst moves "--flag" / "--flag=value" tokens ahead of positional
// arguments so `key <api-key> --json` parses like `key --json <api-key>`.
// The standard flag package stops parsing at the first positional argument.
func reorderFlagsFirst(args []string) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			positional = append(positional, a)
			continue
		}
		flags = append(flags, a)
		// A flag without "=" that expects a value takes the next token.
		takesValue := !strings.Contains(a, "=") && flagTakesValue(a)
		if takesValue && i+1 < len(args) {
			flags = append(flags, args[i+1])
			i++
		}
	}
	return append(flags, positional...)
}

// flagTakesValue reports whether a CLI flag expects a following value.
func flagTakesValue(name string) bool {
	switch strings.TrimLeft(name, "-") {
	case "config", "api-key-env", "model", "enable", "disable":
		return true
	default:
		return false
	}
}

// kiraHTTPClient is the CLI's outbound client for the public catalog endpoint.
func kiraHTTPClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second}
}

// cmdKey saves the Kira API key. The key alone is enough to be useful: the
// catalog is fetched and the text models are stored enabled.
func cmdKey(args []string) error {
	fs := flag.NewFlagSet("key", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", "", "Path to config.json vault")
	keyEnv := fs.String("api-key-env", "", "Environment variable holding the API key")
	syncFlag := fs.Bool("sync", false, "Apply Antigravity sync after saving")
	jsonOut := fs.Bool("json", false, "Emit JSON output")
	if err := fs.Parse(reorderFlagsFirst(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(kiraKeyUsage)
			return nil
		}
		return err
	}
	fail := func(err error) error { return transferCLIError(*jsonOut, err) }

	key := strings.TrimSpace(fs.Arg(0))
	if *keyEnv != "" {
		key = strings.TrimSpace(os.Getenv(*keyEnv))
		if key == "" {
			return fail(fmt.Errorf("environment variable %q is unset or empty", *keyEnv))
		}
	}
	if key == "" {
		return fail(errors.New("usage: kira-antigravity key <api-key> (or --api-key-env NAME)"))
	}

	store, err := config.NewStore(*cfgPath)
	if err != nil {
		return fail(err)
	}
	cfg := store.Get()
	config.EnsureKiraProvider(&cfg)
	idx := config.FindKiraProvider(cfg)

	fetched, ferr := config.FetchKiraTextModels(context.Background(), kiraHTTPClient(), key)
	if ferr != nil {
		fmt.Fprintf(os.Stderr, "! Could not fetch the Kira catalog (%v); saving the key without models.\n", ferr)
	}

	p := cfg.Providers[idx]
	p.APIKey = config.NewSecret(key)
	p.Enabled = true
	if p.BaseURL == "" {
		p.BaseURL = config.DefaultKiraBaseURL
	}
	if p.AuthType == "" {
		p.AuthType = "bearer"
	}
	if len(fetched) > 0 {
		p.Models = config.MergeKiraModels(fetched, p.Models)
	}
	cfg.Providers[idx] = p

	if err := store.Save(cfg); err != nil {
		return fail(err)
	}
	notifyGatewayReload(store.Get())

	enabled := countEnabled(p.Models)
	var syncSt *antigravity.SyncStatus
	if *syncFlag {
		st, serr := antigravity.ApplySync(store.Get())
		if serr != nil {
			return fail(serr)
		}
		syncSt = &st
	}
	if *jsonOut {
		out := map[string]any{"ok": true, "models": len(p.Models), "enabled": enabled, "configPath": store.Path()}
		if syncSt != nil {
			out["antigravity"] = syncSt
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	fmt.Printf("✓ Saved Kira API key (%d text model(s) available, %d enabled)\n", len(p.Models), enabled)
	fmt.Printf("  Config: %s\n", store.Path())
	if syncSt != nil {
		fmt.Printf("✓ Synced %d model(s) to Antigravity\n", len(syncSt.SyncedKeys))
	}
	return nil
}

const kiraKeyUsage = `Usage: kira-antigravity key <api-key> [--api-key-env NAME] [--sync] [--json]

Saves your Kira AI API key and preloads every text model from the Kira catalog
(https://kiraai.vn/api/v1/models). Only "chat" models are added.
`

func countEnabled(models []config.ModelConfig) int {
	n := 0
	for _, m := range models {
		if m.Enabled {
			n++
		}
	}
	return n
}

// cmdModels lists, refreshes, enables or disables Kira models.
func cmdModels(args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", "", "Path to config.json vault")
	refresh := fs.Bool("refresh", false, "Re-fetch the catalog from Kira (keeps enabled flags)")
	enable := fs.String("enable", "", "Comma-separated model IDs to enable")
	disable := fs.String("disable", "", "Comma-separated model IDs to disable")
	all := fs.Bool("all", false, "Enable every model")
	syncFlag := fs.Bool("sync", false, "Apply Antigravity sync after saving")
	jsonOut := fs.Bool("json", false, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(kiraModelsUsage)
			return nil
		}
		return err
	}
	fail := func(err error) error { return transferCLIError(*jsonOut, err) }
	if fs.NArg() != 0 {
		return fail(errors.New("unexpected positional arguments"))
	}

	store, err := config.NewStore(*cfgPath)
	if err != nil {
		return fail(err)
	}
	cfg := store.Get()
	config.EnsureKiraProvider(&cfg)
	idx := config.FindKiraProvider(cfg)
	p := cfg.Providers[idx]

	changed := false
	if *refresh {
		if p.APIKey.IsEmpty() {
			return fail(errors.New("save an API key first: kira-antigravity key <api-key>"))
		}
		fetched, ferr := config.FetchKiraTextModels(context.Background(), kiraHTTPClient(), p.APIKey.Expose())
		if ferr != nil {
			return fail(ferr)
		}
		p.Models = config.MergeKiraModels(fetched, p.Models)
		changed = true
	}

	applyEnable := func(csv string, on bool) error {
		for _, raw := range strings.Split(csv, ",") {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			found := false
			for i := range p.Models {
				if strings.EqualFold(p.Models[i].ID, id) || strings.EqualFold(p.Models[i].Alias, id) {
					p.Models[i].Enabled = on
					found = true
					changed = true
				}
			}
			if !found {
				return fmt.Errorf("model %q is not in the Kira catalog (run `models --refresh`)", id)
			}
		}
		return nil
	}
	if *all {
		for i := range p.Models {
			p.Models[i].Enabled = true
		}
		changed = true
	}
	if *enable != "" {
		if err := applyEnable(*enable, true); err != nil {
			return fail(err)
		}
	}
	if *disable != "" {
		if err := applyEnable(*disable, false); err != nil {
			return fail(err)
		}
	}

	var syncSt *antigravity.SyncStatus
	if changed {
		cfg.Providers[idx] = p
		if err := store.Save(cfg); err != nil {
			return fail(err)
		}
		notifyGatewayReload(store.Get())
		if *syncFlag {
			st, serr := antigravity.ApplySync(store.Get())
			if serr != nil {
				return fail(serr)
			}
			syncSt = &st
		}
	}

	if *jsonOut {
		out := map[string]any{"ok": true, "models": p.Models, "enabled": countEnabled(p.Models), "changed": changed}
		if syncSt != nil {
			out["antigravity"] = syncSt
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return nil
	}

	if len(p.Models) == 0 {
		fmt.Println("No models yet. Save your Kira API key first: kira-antigravity key <api-key>")
		return nil
	}
	sorted := append([]config.ModelConfig(nil), p.Models...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	fmt.Printf("%-32s %-8s %10s %10s  %s\n", "MODEL", "ENABLED", "CONTEXT", "MAX OUT", "NAME")
	for _, m := range sorted {
		fmt.Printf("%-32s %-8s %10d %10d  %s\n", m.ID, map[bool]string{true: "yes", false: "no"}[m.Enabled], m.ContextWindow, m.MaxTokens, m.Name)
	}
	fmt.Printf("\n%d enabled of %d. Toggle with --enable id,id / --disable id or --all.\n", countEnabled(p.Models), len(p.Models))
	return nil
}

const kiraModelsUsage = `Usage: kira-antigravity models [--refresh] [--enable id,id] [--disable id,id] [--all] [--sync] [--json]

Lists the text models Kira AI serves and controls which ones Antigravity sees.
  --refresh        Re-download the catalog from https://kiraai.vn/api/v1/models
  --enable ...     Enable the listed model IDs (comma-separated)
  --disable ...    Disable the listed model IDs
  --all            Enable every model
`

// cmdTestTools verifies function calling against the configured Kira model.
func cmdTestTools(args []string) error {
	fs := flag.NewFlagSet("test-tools", flag.ExitOnError)
	cfgPath := fs.String("config", "", "Path to config.json vault")
	modelFlag := fs.String("model", "", "Model ID (defaults to the first enabled model)")
	jsonOut := fs.Bool("json", false, "Emit JSON output")
	_ = fs.Parse(args)

	fail := func(msg string) error {
		if *jsonOut {
			printCLIErrorJSON(msg)
			return errSilent
		}
		return errors.New(msg)
	}

	store, err := config.NewStore(*cfgPath)
	if err != nil {
		return fail(err.Error())
	}
	cfg := store.Get()
	idx := config.FindKiraProvider(cfg)
	if idx < 0 {
		return fail("no Kira provider configured; run `kira-antigravity key <api-key>` first")
	}
	p := cfg.Providers[idx]
	modelID := strings.TrimSpace(*modelFlag)
	if modelID == "" {
		for _, m := range p.Models {
			if m.Enabled {
				modelID = m.ID
				break
			}
		}
	}
	if modelID == "" {
		return fail("no enabled model; add one with `kira-antigravity models --all`")
	}

	base := antigravity.EndpointBase(cfg)
	client := &http.Client{Timeout: 40 * time.Second}
	payload := fmt.Sprintf(`{"providerId":%q,"modelId":%q}`, p.ID, modelID)
	resp, err := client.Post(base+"/api/v1/providers/test-tools", "application/json", strings.NewReader(payload))
	if err != nil {
		return fail("gateway offline at " + base + " (start with `kira-antigravity serve`): " + err.Error())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if *jsonOut {
		fmt.Println(string(body))
		var parsed map[string]any
		if json.Unmarshal(body, &parsed) == nil {
			if ok, _ := parsed["ok"].(bool); !ok {
				return errSilent
			}
		}
		return nil
	}
	var parsed struct {
		OK        bool   `json:"ok"`
		ToolName  string `json:"toolName"`
		Error     string `json:"error"`
		LatencyMs int64  `json:"latencyMs"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fail("gateway returned an unreadable probe response")
	}
	if parsed.OK {
		fmt.Printf("✓ %s emitted tool call %q (%dms)\n", modelID, parsed.ToolName, parsed.LatencyMs)
		return nil
	}
	detail := strings.TrimSpace(parsed.Error)
	if detail == "" {
		detail = "upstream did not emit a tool call"
	}
	return fail(fmt.Sprintf("tool call test failed for %s: %s", modelID, detail))
}
