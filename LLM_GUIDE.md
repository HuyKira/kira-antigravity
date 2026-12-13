# kira-antigravity — For LLMs / AI Agents

`kira-antigravity` is a local loopback gateway (default `http://127.0.0.1:24181`)
plus an Antigravity sidecar. It manages exactly one provider: **Kira AI**
(`https://kiraai.vn/api/v1`, OpenAI Chat Completions dialect).

## Facts an agent needs

- **Models come from the Kira catalog**: `GET https://kiraai.vn/api/v1/models`.
  Only entries with `type == "chat"` and `status == "active"` are exposed.
- **Context window** = catalog `input_limit`; **max output** = catalog `output_limit`.
  These are stored verbatim as `contextWindow` and `maxTokens`/`defaultMaxOut`.
- Non-text models (image, video, audio, TTS) are intentionally excluded.
- The API key is stored in a `0600` vault and is masked in every API response.
- Multiple keys are supported: `POST /api/v1/kira/key` appends to the pool,
  `POST /api/v1/kira/keys/rotation` sets `round-robin` or `random`, and
  `POST /api/v1/kira/keys/remove` / `/reveal` delete or expose one key by id.

## Commands

```bash
kira-antigravity key <api-key> --sync     # save key + load text models + sync Antigravity
kira-antigravity models [--refresh] [--enable id,id] [--disable id,id] [--all] [--sync] [--json]
kira-antigravity status --json
kira-antigravity doctor --json
kira-antigravity test-tools --model <id> --json
kira-antigravity serve [--port 24181]
kira-antigravity sync-antigravity [--remove] [--unlock-orchestrator]
```

## HTTP API (admin, loopback only)

- `GET  /api/v1/config` — config with the API key masked
- `POST /api/v1/kira/key` — `{"apiKey": "..."}`; saves the key and refreshes the catalog
- `POST /api/v1/kira/models/refresh` — re-download the catalog
- `POST /api/v1/kira/models` — `{"enabled": ["id", ...]}`; unknown IDs are rejected
- `GET  /api/v1/kira/keys` — key pool with masked values
- `POST /api/v1/kira/keys/remove` — `{"id": "..."}` deletes one key
- `POST /api/v1/kira/keys/reveal` — `{"id": "..."}` returns that key's raw value
- `POST /api/v1/kira/keys/rotation` — `{"mode": "round-robin" | "random"}`
- `GET  /api/v1/overview`, `GET /healthz`

## Inference wire

Antigravity calls the gateway as if it were Gemini:
`POST /v1beta/models/<model>:generateContent` (and `:streamGenerateContent`,
`:countTokens`). The gateway translates to `/v1/chat/completions` upstream and
returns Gemini-shaped responses, including tool calls.

Never echo raw API keys in logs or replies.
