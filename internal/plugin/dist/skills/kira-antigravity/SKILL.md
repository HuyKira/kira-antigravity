---
name: kira-antigravity
description: Put Kira AI models inside Google Antigravity — save the Kira API key, load the text models from the Kira catalog (context window and max output taken from the API), toggle which models appear in the picker, and diagnose the local gateway. Use for Kira model setup, gateway health, routing, and version checks.
---

# kira-antigravity Agent Playbook

`kira-antigravity` is a local loopback gateway plus an Antigravity sidecar. It manages exactly one provider: **Kira AI** (`https://kiraai.vn/api/v1`).

## 1. Connect a key (the only required step)

```bash
kira-antigravity key <api-key> --sync
```

This saves the key to a `0600` vault and loads every text (`type: "chat"`) model from `https://kiraai.vn/api/v1/models`. For each model the gateway stores:

- `contextWindow` = the catalog's `input_limit`
- `maxTokens` / `defaultMaxOut` = the catalog's `output_limit`

Image, video and audio models are deliberately not exposed to Antigravity.

## 2. Manage models

```bash
kira-antigravity models                    # table: id, enabled, context, max out
kira-antigravity models --refresh          # re-download the catalog, keep your toggles
kira-antigravity models --enable kira-3.5-pro,kira-coding
kira-antigravity models --disable kira-2.5-flash
kira-antigravity models --all --sync       # enable everything and sync Antigravity
```

## 3. Diagnose

- `kira-antigravity status --json` — gateway endpoint, uptime, in-flight, health, sync state
- `kira-antigravity doctor --json` — validation, plugin version, probes, launchd/trust state
- `kira-antigravity test-tools --json` — confirms the selected model emits Antigravity-style tool calls

## 4. Read-only MCP tools

When the `kira-antigravity-telemetry` MCP server is enabled: `byom_status`, `byom_stats`, `byom_routes`, `byom_models`. They never accept inference requests and never mutate config.

## 5. Studio panel

The **Kira Studio** sidecar (or `http://127.0.0.1:24181/studio`) offers the same two actions as the CLI: paste the API key, then toggle models. Saving triggers an Antigravity sync automatically.

Never echo raw API keys in logs or replies.
