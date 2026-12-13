# Kiến trúc kira-antigravity

## 1. Luồng request

```
Antigravity (App 2.0 / IDE / CLI)
        │  Gemini wire: /v1beta/models/<id>:generateContent
        ▼
kira-antigravity gateway (127.0.0.1:24181)
        │  guardrails + router
        ▼
Gemini → OpenAI Chat Completions translator
        │  HTTPS + Bearer <Kira API key>
        ▼
https://kiraai.vn/api/v1/chat/completions
```

- **Ingress** (`internal/server/proxy.go`): đọc body có giới hạn 32 MB; `:countTokens` ước lượng cục bộ, không gọi upstream.
- **Router** (`internal/router/`): resolve theo model ID/alias, tier map (`flash`, `flash_lite`, `pro`), background guard, multimodal reroute và fallback; circuit breaker bảo vệ provider.
- **Translator** (`internal/protocol/openai.go` + `shared.go`): map tool schema, tool call/result, ảnh inline, `reasoning_effort`, và trả response dạng Gemini (kể cả SSE).
- **Giới hạn output**: `resolveMaxOutputTokens` lấy `defaultMaxOut` (= catalog `output_limit`), clamp theo `maxTokens` và headroom của context window.

## 2. Catalog Kira

`internal/config/kira.go` là nguồn duy nhất của định nghĩa model:

| Catalog Kira | Trường lưu |
|---|---|
| `input_limit` | `contextWindow` |
| `output_limit` | `maxTokens` + `defaultMaxOut` |
| `input_types` | `inputs` (`text`, `image`, `pdf`, `video`, `audio`) |
| `type == "chat"` | điều kiện để được đưa vào picker |

`EnsureKiraProvider` chuẩn hoá vault về duy nhất provider `kira` khi load, nên
vault từ bản cũ không thể lái traffic sang endpoint khác.

## 3. Tích hợp Antigravity (`internal/antigravity/`)

| Bề mặt | Cơ chế | File |
|---|---|---|
| Desktop App 2.0 / IDE | Shell env hook chỉ inject khi `ANTIGRAVITY_RESOLVING_ENVIRONMENT=1` (hoặc VS Code resolve env) và gateway `/healthz` còn sống | `env.sh` + RC files |
| CLI `agy` | `customModelsConfig.customModels` → `gemini-api://http://127.0.0.1:<port>/models/<id>` | `~/.gemini/antigravity-cli/settings.json` |
| Hub (IDE 2.9+) | cùng cấu trúc `customModels` | `~/.gemini/antigravity/settings.json` |
| IDE | `jetski.cloudCodeUrl` + `codeiumDev.languageServerEnv` | `Antigravity IDE/User/settings.json` |

Không sửa `Antigravity.app`, `app.asar` hay `language_server`; mọi entry thuộc
gateway đều được nhận diện bằng prefix và có thể gỡ sạch bằng
`sync-antigravity --remove`.

## 4. Bảo mật

| Lớp | Kiểm soát |
|---|---|
| Bind | Chỉ loopback (`127.0.0.1`, `::1`, `localhost`); `0.0.0.0` bị từ chối khi load và save |
| Admin API | Kiểm tra Host loopback, chặn `Sec-Fetch-Site: cross-site`, allowlist `Origin`, bắt buộc `Content-Type: application/json` cho mutation |
| SSRF | Remote URL phải `https://`; chặn metadata/link-local; redirect được kiểm tra lại từng hop |
| Secret | Vault `0600` trong thư mục `0700`; `apiKey` và `customHeaders` bị mask trong JSON |
| Telemetry | Không lưu prompt; lỗi upstream được lọc trước khi ghi `metrics.json` |

## 5. Invariant

1. **Không emit thought signature giả** lên Gemini wire. Mọi `thoughtSignature` phải là base64 chuẩn hoặc placeholder `protocol.PlaceholderThoughtSignature`.
2. **Tool call/result phải ghép cặp**; translator chuẩn hoá khi lịch sử bị compaction cắt mất một nửa.
3. **`maxTokens` không vượt quá headroom** của context window.
