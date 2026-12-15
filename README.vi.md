<p align="center">
  <img src="docs/images/logo.png" alt="Kira AI" width="76" />
</p>

<h1 align="center">kira-antigravity</h1>

<p align="center">
  <strong>Đưa các model của Kira AI vào Google Antigravity (Desktop App, IDE và CLI)</strong>
</p>

<p align="center">
  <a href="README.md">English</a> ·
  <a href="#cài-đặt">Cài đặt</a> ·
  <a href="#bắt-đầu-nhanh">Bắt đầu nhanh</a> ·
  <a href="#kira-studio">Kira Studio</a> ·
  <a href="#lệnh-cli">Lệnh CLI</a> ·
  <a href="docs/ARCHITECTURE.md">Kiến trúc</a>
</p>

---

**kira-antigravity** là dự án mã nguồn mở gồm gateway chạy cục bộ (loopback) và plugin chính thức cho Google Antigravity, giúp đưa toàn bộ model chat của [Kira AI](https://kiraai.vn) vào danh sách chọn model cạnh Gemini và Claude.

Bạn chỉ cần dán API key Kira một lần — plugin tự tải danh sách model text từ `https://kiraai.vn/api/v1/models` kèm đúng context window, max output, icon từng model và cấu hình thinking effort linh hoạt.

## Tính năng nổi bật

- **Không can thiệp file ứng dụng**: không sửa `Antigravity.app`, `app.asar` hay `language_server`. Toàn bộ chạy qua gateway loopback `127.0.0.1:24181` và cơ chế plugin chính thức của Antigravity.
- **Hỗ trợ nhiều API key (key pool)**: lưu nhiều API key Kira trong vault quyền `0600` và tự động xoay vòng request theo chế độ **Round-robin** (theo thứ tự) hoặc **Random** (ngẫu nhiên).
- **Đồng bộ catalog trực tiếp từ API Kira**: chỉ nạp các model có `type: "chat"` (`input_limit` → context window, `output_limit` → max output, `input_types` → biểu tượng đầu vào, `icon_svg` / `icon_url` → icon model).
- **Thinking effort linh hoạt**: bật mặc định 4 mức (**Low**, **Medium**, **High** mặc định, **Extra High**) và có nút **Edit** chỉnh riêng từng model (ví dụ `low, high, max` cho DeepSeek) hoặc tắt thinking nếu không cần.
- **Giao diện Kira Studio tích hợp sẵn**: hiển thị trực tiếp dạng sidecar trong Antigravity (hoặc mở trên trình duyệt tại `http://127.0.0.1:24181/studio`), tự thích ứng theme sáng/tối và hỗ trợ **Test** trực tiếp từng model.
- **An toàn và bảo mật cục bộ**: chỉ bind loopback, chặn DNS rebinding và cross-site trên Admin API, che API key trong mọi log/export, không lưu prompt và không đụng tới Google OAuth token.

## Hình ảnh giao diện

<p align="center">
  <img src="docs/images/studio.png" alt="Giao diện Kira AI Studio trong Antigravity" width="820" />
</p>

<p align="center">
  <img src="docs/images/thinking-modal.png" alt="Popup chỉnh sửa mức thinking effort cho từng model" width="820" />
</p>

## Cài đặt

### macOS / Linux (cài nhanh 1 lệnh)

```bash
curl -fsSL https://raw.githubusercontent.com/huykira/kira-antigravity/main/get.sh | bash
```

### Windows (PowerShell)

```powershell
irm https://raw.githubusercontent.com/huykira/kira-antigravity/main/get.ps1 | iex
```

### Build từ mã nguồn

Cần **Go 1.26+** và **Node.js 20+**:

```bash
git clone https://github.com/huykira/kira-antigravity.git
cd kira-antigravity
make sync-plugin
make install-local          # cài vào ~/.local/bin/kira-antigravity
kira-antigravity install-plugin
kira-antigravity install    # cài background service + đồng bộ Antigravity
```

> Trên macOS, hãy đảm bảo `~/.local/bin` nằm trong `PATH` (ví dụ thêm `export PATH="$HOME/.local/bin:$PATH"` vào `~/.zshrc`). Xem thêm [Hướng dẫn đa nền tảng](docs/CROSS_PLATFORM.md) và [Xử lý sự cố macOS](docs/TROUBLESHOOTING_MACOS.md).

## Bắt đầu nhanh

### Cách 1 — Dùng Kira Studio (khuyên dùng)

1. Mở panel sidecar **Kira AI** trong Antigravity (hoặc mở `http://127.0.0.1:24181/studio`).
2. Dán API key lấy từ [kiraai.vn](https://kiraai.vn) rồi bấm **Add key**.
3. Bật những model bạn muốn hiển thị trong Antigravity rồi bấm **Save models**.
4. Bấm **Edit** trên từng model nếu muốn tùy chỉnh mức thinking effort (ví dụ `low, high, max`), hoặc bấm **Test** để kiểm tra kết nối.
5. Khởi động lại Antigravity (hoặc chạy **Developer: Reload Window** trên Antigravity IDE) để cập nhật danh sách model trong khung chat.

> **Lưu ý trên Windows (Antigravity Desktop App 2.0):** Ứng dụng Desktop trên Windows không nạp shell hook như macOS/Linux, nên mở bằng biểu tượng Antigravity thông thường sẽ bỏ qua gateway cục bộ. Sau khi lưu model, hãy **thoát hẳn Antigravity** (kể cả biểu tượng dưới khay hệ thống) rồi mở lại bằng shortcut **Antigravity (Kira AI)** được tạo sẵn trên Desktop / Start Menu (hoặc chạy `%APPDATA%\kira-antigravity\launch-antigravity.cmd`).

### Cách 2 — Dùng CLI

```bash
# Lưu API key Kira, tải catalog model và đồng bộ vào Antigravity:
kira-antigravity key <api-key-cua-ban> --sync

# Xem danh sách model kèm context window và max out:
kira-antigravity models

# Làm mới danh sách model từ API Kira (giữ nguyên cấu hình bật/tắt & thinking):
kira-antigravity models --refresh

# Bật/tắt model cụ thể và đồng bộ:
kira-antigravity models --enable kira-3.5-pro,deepseek-v4.1-flash-1017 --sync
kira-antigravity models --disable kira-2.5-flash --sync
```

> **Nhiều API key:** thêm key thứ hai trở đi ngay trong **Kira Studio** hoặc bằng lệnh `kira-antigravity key <key>`. Chế độ xoay vòng **Round-robin** / **Random** áp dụng tức thì mà không cần khởi động lại.

## Kira Studio

Kira Studio chạy dưới dạng sidecar ngay trong Antigravity (và bản web tại `http://127.0.0.1:24181/studio`):

- **API keys**: thêm nhiều key, gắn nhãn tùy chọn, hiện/xóa từng key và đổi chế độ xoay vòng.
- **Models**: tìm kiếm nhanh, xem icon từng model và biểu tượng đầu vào (`text`, `image`, `pdf`, `video`, `audio`), bật/tắt model, chỉnh sửa mức thinking effort riêng cho từng model và test độ trễ trực tiếp.

## Lệnh CLI

| Lệnh | Chức năng |
|---|---|
| `kira-antigravity key <api-key> [--sync]` | Lưu API key + tải toàn bộ model chat từ Kira AI |
| `kira-antigravity models [--refresh] [--enable id] [--disable id] [--all] [--sync] [--json]` | Xem, làm mới và bật/tắt model |
| `kira-antigravity serve` | Chạy gateway loopback (`127.0.0.1:24181`) |
| `kira-antigravity sync-antigravity [--remove] [--unlock-orchestrator]` | Đồng bộ hoặc gỡ cấu hình tích hợp Antigravity |
| `kira-antigravity status [--json]` | Xem trạng thái gateway, circuit breaker và các model đã đồng bộ |
| `kira-antigravity doctor [--json]` | Chẩn đoán toàn diện (vault, LaunchAgent/service, plugin, chứng chỉ, test probe) |
| `kira-antigravity test-tools [--model id] [--json]` | Kiểm tra khả năng gọi tool với model Kira |
| `kira-antigravity install` / `install-plugin` | Cài background service và plugin sidecar cho Antigravity |
| `kira-antigravity uninstall [--purge]` | Gỡ service, hook và cấu hình (`--purge` xóa luôn vault và plugin) |
| `kira-antigravity export-config` / `import-config` | Xuất/nhập cấu hình (API key luôn được che) |
| `kira-antigravity update [--check] [--yes]` | Tự cập nhật từ GitHub Releases kèm kiểm tra SHA-256 |
| `kira-antigravity mcp` | MCP server chỉ đọc (`byom_status`, `byom_stats`, `byom_routes`, `byom_models`) |

## Cấu hình

File vault được lưu với quyền `0600` tại:
- **macOS**: `~/Library/Application Support/kira-antigravity/config.json`
- **Linux**: `~/.config/kira-antigravity/config.json`
- **Windows**: `%APPDATA%\kira-antigravity\config.json`

Có thể đổi thư mục lưu bằng biến môi trường `KIRA_AG_CONFIG_DIR`.

## Bảo mật

- **Chỉ bind loopback**: chỉ lắng nghe trên `127.0.0.1` / `::1` / `localhost` (từ chối `0.0.0.0`).
- **Bảo vệ Admin API**: kiểm tra `Host` loopback, chặn cross-site (`Sec-Fetch-Site` / `Origin`) và bắt buộc `Content-Type: application/json` với mọi thao tác ghi.
- **Bảo vệ bí mật**: file vault `0600` trong thư mục `0700`; API key luôn bị che trong JSON response, export và kết quả `doctor`.
- **Riêng tư**: không lưu nội dung prompt xuống đĩa; không đọc hoặc lưu Google OAuth token.

## Đóng góp

Rất hoan nghênh mọi đóng góp, báo lỗi và pull request từ cộng đồng!
- Xem [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) và [CODING_STANDARDS.md](CODING_STANDARDS.md) trước khi tạo PR.
- Chạy `make check && go test -race -count=1 ./...` trước khi commit.
- Xem [docs/BUG_REPORTING.md](docs/BUG_REPORTING.md) khi cần báo lỗi.

## Giấy phép

MIT — xem chi tiết trong [LICENSE](LICENSE).
