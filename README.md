<p align="center">
  <img src="docs/images/logo.png" alt="Kira AI" width="76" />
</p>

<h1 align="center">kira-antigravity</h1>

<p align="center">
  <strong>Use Kira AI models inside Google Antigravity (Desktop App, IDE, and CLI)</strong>
</p>

<p align="center">
  <a href="README.vi.md">Tiếng Việt</a> ·
  <a href="#installation">Installation</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#kira-studio">Kira Studio</a> ·
  <a href="#cli-reference">CLI</a> ·
  <a href="docs/ARCHITECTURE.md">Architecture</a>
</p>

---

**kira-antigravity** is an open-source, loopback-only gateway and official Antigravity plugin that brings every chat model from [Kira AI](https://kiraai.vn) directly into Google Antigravity's model picker alongside Gemini and Claude.

Paste your Kira API key once — the plugin fetches all text chat models from `https://kiraai.vn/api/v1/models` with exact context windows, max outputs, model icons, and configurable thinking effort levels.

## Highlights

- **Zero app patching**: never modifies `Antigravity.app`, `app.asar`, or `language_server`. Runs cleanly over loopback `127.0.0.1:24181` using Antigravity's plugin and environment integration.
- **API key pool & rotation**: add one or multiple Kira API keys in an encrypted-permission (`0600`) local vault and rotate requests using **Round-robin** or **Random** mode.
- **Live catalog sync**: automatically imports `type: "chat"` models from Kira AI (`input_limit` → context window, `output_limit` → max output, `input_types` → capability badges, `icon_svg` / `icon_url` → model icons).
- **Configurable thinking effort**: enabled by default with 4 levels (**Low**, **Medium**, **High** default, **Extra High**) and a per-model **Edit** modal to customize effort levels (e.g. `low, high, max` for DeepSeek) or turn thinking off.
- **Built-in Kira Studio UI**: native dark/light sidecar panel inside Antigravity (and browser fallback at `http://127.0.0.1:24181/studio`) with per-model live **Test** checks.
- **Local-first security**: loopback-only bind, DNS-rebinding & CSRF protection on admin APIs, masked secrets in all outputs, zero prompt logging, and untouched Google OAuth tokens.

## Screenshots

<p align="center">
  <img src="docs/images/studio.png" alt="Kira AI Studio panel inside Antigravity" width="820" />
</p>

<p align="center">
  <img src="docs/images/thinking-modal.png" alt="Per-model thinking effort editor" width="820" />
</p>

## Installation

### macOS / Linux (one-line installer)

```bash
curl -fsSL https://raw.githubusercontent.com/huykira/kira-antigravity/main/get.sh | bash
```

### Windows (PowerShell)

```powershell
irm https://raw.githubusercontent.com/huykira/kira-antigravity/main/get.ps1 | iex
```

### Build from source

Requires **Go 1.26+** and **Node.js 20+**:

```bash
git clone https://github.com/huykira/kira-antigravity.git
cd kira-antigravity
make sync-plugin
make install-local          # installs to ~/.local/bin/kira-antigravity
kira-antigravity install-plugin
kira-antigravity install    # installs background service + Antigravity sync
```

> On macOS, make sure `~/.local/bin` is in your `PATH` (e.g. `export PATH="$HOME/.local/bin:$PATH"` in `~/.zshrc`). See [Cross-Platform Guide](docs/CROSS_PLATFORM.md) and [macOS Troubleshooting](docs/TROUBLESHOOTING_MACOS.md) for details.

## Quick start

### Option 1 — Via Kira Studio (recommended)

1. Open the **Kira AI** sidecar panel inside Antigravity (or visit `http://127.0.0.1:24181/studio`).
2. Paste your Kira AI API key (get one at [kiraai.vn](https://kiraai.vn)) and click **Add key**.
3. Toggle the models you want to expose in Antigravity and click **Save models**.
4. Click **Edit** on any model to customize its thinking effort levels (e.g. `low, high, max`), or **Test** to verify live latency.
5. Restart Antigravity (or run **Developer: Reload Window** in Antigravity IDE) to refresh the chat model picker.

> **Windows (Antigravity Desktop App 2.0):** Windows apps do not load Unix shell hooks, so opening the regular Antigravity icon bypasses the local gateway. After saving your models, **fully quit Antigravity** (including the system tray) and launch it from the **Antigravity (Kira AI)** shortcut created on your Desktop / Start Menu (or run `%APPDATA%\kira-antigravity\launch-antigravity.cmd`).

### Option 2 — Via CLI

```bash
# Save your Kira API key, fetch the catalog, and sync Antigravity:
kira-antigravity key <your-kira-api-key> --sync

# List available models with context window and max output:
kira-antigravity models

# Refresh the catalog while preserving your enabled models & custom thinking settings:
kira-antigravity models --refresh

# Enable or disable specific models and sync:
kira-antigravity models --enable kira-3.5-pro,deepseek-v4.1-flash-1017 --sync
kira-antigravity models --disable kira-2.5-flash --sync
```

> **Multiple API keys:** add more keys via **Kira Studio** or `kira-antigravity key <key>`. Switch between **Round-robin** and **Random** rotation anytime — changes apply immediately without restarting.

## Kira Studio

Kira Studio runs as a native Antigravity sidecar panel and is also accessible at `http://127.0.0.1:24181/studio`:

- **API keys**: manage multiple keys, assign optional labels, reveal/delete individual keys, and switch rotation strategy.
- **Models**: search across all Kira chat models, view icons and capability chips (`text`, `image`, `pdf`, `video`, `audio`), toggle visibility in Antigravity, edit per-model thinking effort levels, and run live connectivity tests.

## CLI reference

| Command | Description |
|---|---|
| `kira-antigravity key <api-key> [--sync]` | Save a Kira API key and preload all chat models from Kira AI |
| `kira-antigravity models [--refresh] [--enable id] [--disable id] [--all] [--sync] [--json]` | List, refresh, and toggle models |
| `kira-antigravity serve` | Start the loopback gateway (`127.0.0.1:24181`) |
| `kira-antigravity sync-antigravity [--remove] [--unlock-orchestrator]` | Sync or clean up Antigravity integration hooks & settings |
| `kira-antigravity status [--json]` | Show gateway status, circuit breaker health, and synced models |
| `kira-antigravity doctor [--json]` | Run full diagnostics (config, LaunchAgent/service, plugin, trust store, live probe) |
| `kira-antigravity test-tools [--model id] [--json]` | Verify end-to-end tool calling against a Kira model |
| `kira-antigravity install` / `install-plugin` | Install background service and Antigravity sidecar plugin |
| `kira-antigravity uninstall [--purge]` | Remove service, hooks, and synced settings (`--purge` also deletes vault & plugin) |
| `kira-antigravity export-config` / `import-config` | Export/import config (secrets are always redacted) |
| `kira-antigravity update [--check] [--yes]` | Self-update from GitHub Releases with SHA-256 verification |
| `kira-antigravity mcp` | Read-only MCP server (`byom_status`, `byom_stats`, `byom_routes`, `byom_models`) |

## Configuration

The vault is stored with `0600` permissions at:
- **macOS**: `~/Library/Application Support/kira-antigravity/config.json`
- **Linux**: `~/.config/kira-antigravity/config.json`
- **Windows**: `%APPDATA%\kira-antigravity\config.json`

Override the config directory on any OS with `KIRA_AG_CONFIG_DIR`.

## Security

- **Loopback only**: binds strictly to `127.0.0.1` / `::1` / `localhost` (`0.0.0.0` is rejected).
- **Admin API guards**: validates loopback `Host`, blocks cross-site requests (`Sec-Fetch-Site` / `Origin`), and enforces `Content-Type: application/json` on mutations.
- **Secret handling**: vault stored at `0600` inside a `0700` directory; API keys are masked in every status, export, and diagnostic output.
- **Privacy**: prompts and responses are never written to disk; Google OAuth tokens are never read or stored.

## Contributing

Contributions, bug reports, and pull requests are welcome!
- Read [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and [CODING_STANDARDS.md](CODING_STANDARDS.md) before submitting PRs.
- Run `make check && go test -race -count=1 ./...` before committing.
- See [docs/BUG_REPORTING.md](docs/BUG_REPORTING.md) for reporting issues.

## License

MIT — see [LICENSE](LICENSE).
