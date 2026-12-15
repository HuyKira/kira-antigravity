$ErrorActionPreference = "Stop"

# One-command installer for kira-antigravity on Windows (PowerShell).
$RepoDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$BinDir = Join-Path $env:LOCALAPPDATA "kira-antigravity\bin"
$BinPath = Join-Path $BinDir "kira-antigravity.exe"

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    Write-Error "Go 1.26+ is required to build kira-antigravity from source."
    exit 1
}

Write-Host "==> Syncing embedded plugin & building kira-antigravity.exe..."
New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
Push-Location $RepoDir
try {
    if (Test-Path "internal\plugin\dist") {
        Remove-Item -Recurse -Force "internal\plugin\dist"
    }
    New-Item -ItemType Directory -Force -Path "internal\plugin\dist" | Out-Null
    Copy-Item -Recurse -Force "plugin\*" "internal\plugin\dist\"
    & go build -trimpath -ldflags="-s -w" -o $BinPath .\cmd\kira-antigravity
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}
Write-Host "Installed binary: $BinPath"

# Add BinDir to User PATH if missing
$UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
if (-not ($UserPath -split ";" | Where-Object { $_ -eq $BinDir })) {
    $NewPath = if ([string]::IsNullOrWhiteSpace($UserPath)) { $BinDir } else { "$UserPath;$BinDir" }
    [Environment]::SetEnvironmentVariable("Path", $NewPath, "User")
    $env:Path = "$env:Path;$BinDir"
    Write-Host "Added $BinDir to User PATH."
}

Write-Host "==> Installing Startup launcher & Antigravity integration..."
& $BinPath install --sync

Write-Host "==> Installing Antigravity plugin (Kira Studio, MCP, Hooks)..."
& $BinPath install-plugin --source (Join-Path $RepoDir "plugin")

Write-Host "==> Running diagnostics..."
& $BinPath doctor

Write-Host ""
Write-Host "Ready!"
Write-Host "  1. Open Antigravity -> Kira AI sidecar (or http://127.0.0.1:24181/studio)"
Write-Host "  2. Paste your Kira AI API key, toggle the models you want, and click Save models."
Write-Host "  3. IMPORTANT on Windows: fully quit Antigravity (including the system tray), then open it via"
Write-Host "     the 'Antigravity (Kira AI)' shortcut on your Desktop/Start Menu (or %APPDATA%\kira-antigravity\launch-antigravity.cmd)."
