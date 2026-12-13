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

Write-Host "==> Installing Antigravity plugin (BYOM Studio, MCP, Hooks)..."
& $BinPath install-plugin --source (Join-Path $RepoDir "plugin")

Write-Host "==> Running diagnostics..."
& $BinPath doctor

Write-Host ""
Write-Host "Ready!"
Write-Host "  1. Open Antigravity IDE -> right pane -> BYOM Studio"
Write-Host "  2. Add a provider, paste your Base URL & API key, pick or fetch models, and click Save & Apply."
