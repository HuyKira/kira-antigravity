# Reporting bugs in kira-antigravity

Found something broken? This guide gets your report to the maintainer fast — with or without a GitHub account. Back to the [README](../README.md) · [Tiếng Việt README](../README.vi.md).

## 1. Update first

A newer release often already fixes the symptom:

```bash
kira-antigravity check-update
```

If an update is available, re-run the installer (it updates in place):

```bash
# macOS / Linux
curl -fsSL https://raw.githubusercontent.com/huykira/kira-antigravity/main/get.sh | bash

# Windows (PowerShell)
irm https://raw.githubusercontent.com/huykira/kira-antigravity/main/get.ps1 | iex
```

## 2. What to include

- OS and architecture (e.g. `macOS 14.7 arm64`, `Ubuntu 24.04 x86_64`).
- `kira-antigravity --version`, and whether you use the Antigravity **Desktop App** or the **IDE**.
- Install origin from `kira-antigravity doctor --json` → `build.origin`: `release` (official binary) vs `source` (self-built).
- The exact error plus steps to reproduce.

**Redaction checklist — remove before sharing anything:**

- [ ] API keys and `ksk_…` tokens
- [ ] OAuth access/refresh tokens and cookies
- [ ] Passwords and SSH keys
- [ ] Personal email addresses and private hostnames/paths
- [ ] Unrelated files, chats, or prompt contents

`kira-antigravity doctor --json` already masks every API key and token, so its output is safe to attach after a quick scan.

## 3. Ways to report

### Option 1 — GitHub issue (fastest)

Use the [bug report template](https://github.com/huykira/kira-antigravity/issues/new?template=bug_report.md), or with the `gh` CLI:

```bash
gh issue create --repo huykira/kira-antigravity --title "<title>" --body "<body>"
```

### Option 2 — Ask your Antigravity AI agent

Just describe the problem to your AI assistant in Antigravity. The bundled `kira-antigravity` skill follows [LLM_GUIDE.md](../LLM_GUIDE.md): it diagnoses your setup, checks for updates, redacts all secrets, and drafts a GitHub issue for you. It is **strictly opt-in** — nothing is collected or sent without your explicit approval of the full draft, and personal or sensitive data is never included.