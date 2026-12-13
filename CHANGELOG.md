# Changelog

## 1.0.0 — Initial public release

**Kira AI models inside Google Antigravity** (Desktop App, IDE, and CLI `agy`).

### Added

- Built-in **Kira AI** provider (`https://kiraai.vn/api/v1`, OpenAI Chat Completions) over a loopback-only gateway (`127.0.0.1:24181`).
- **API key pool & rotation**: store multiple Kira API keys in the `0600` vault with **Round-robin** (default) and **Random** rotation, plus per-key **Show** and **Delete** in Kira Studio.
- **Live catalog sync**: `kira-antigravity key <api-key>` and `models --refresh` load all `type: "chat"` models from `https://kiraai.vn/api/v1/models` (`input_limit` → context window, `output_limit` → max output, `input_types` → capability icons, `icon_svg` / `icon_url` → model icons with Kira AI logo fallback).
- **Thinking effort**: enabled by default with 4 levels (`Low`, `Medium`, `High` default, `Extra High`) plus a per-model **Edit** modal in Kira Studio and `POST /api/v1/kira/model` endpoint to customize effort levels (e.g. `low, high, max`).
- **Kira Studio** sidecar UI: high-contrast dark/light host theme adaptation, EN/VI i18n, search, per-model live **Test**, and browser fallback at `http://127.0.0.1:24181/studio`.
- Kira HTTP API: `GET /api/v1/kira/keys`, `POST /api/v1/kira/key`, `/api/v1/kira/keys/{remove,reveal,rotation}`, `/api/v1/kira/models/refresh`, `/api/v1/kira/models`, `/api/v1/kira/model`.
- CLI commands: `key`, `models`, `serve`, `sync-antigravity`, `status`, `doctor`, `test-tools`, `install`, `install-plugin`, `uninstall`, `export-config`, `import-config`, `update`, and read-only `mcp`.
