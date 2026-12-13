# kira-antigravity Agent Guidelines

`kira-antigravity` puts Kira AI models inside Google Antigravity. There is one provider (Kira) and one key.

- Save or change the key with `kira-antigravity key <api-key>` (or `--api-key-env NAME`); this also loads the text models from `https://kiraai.vn/api/v1/models`.
- List, refresh and toggle models with `kira-antigravity models [--refresh] [--enable id] [--disable id] [--all] [--sync] [--json]`.
- Health and diagnostics: `kira-antigravity status --json`, `kira-antigravity doctor --json`, `kira-antigravity test-tools --json`.
- The Studio panel is the **Kira Studio** sidecar; the read-only MCP tools (`byom_status`, `byom_stats`, `byom_routes`, `byom_models`) expose the same state.

Only Kira catalog entries whose `type` is `chat` are exposed. The model's context window comes from the API's `input_limit`, and its max output from `output_limit`. Never echo raw API keys in logs or replies.
