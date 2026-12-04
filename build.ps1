param(
    [switch]$Release,
    [switch]$Test,
    [switch]$Clean,
    [switch]$PreviewDialogs,
    [ValidateSet("", "en", "de")]
    [string]$Lang = "",
    [string]$Version = ""
)

$ErrorActionPreference = "Stop"

if ($Clean) {
    if (Test-Path -LiteralPath "bin") {
        Remove-Item -LiteralPath "bin" -Recurse -Force
    }
    go clean -testcache
    return
}

if ($PreviewDialogs) {
    # Shows every install, uninstall and update message box with made-up
    # details. Nothing is installed, removed or changed.
    $savedPreview, $savedLang = $env:DOUBLETAKE_PREVIEW_DIALOGS, $env:DOUBLETAKE_LANG
    $env:DOUBLETAKE_PREVIEW_DIALOGS = "1"
    if ($Lang) { $env:DOUBLETAKE_LANG = $Lang }
    try {
        go test -run '^TestPreviewDialogs$' -count=1 -timeout 0 -v ./cmd/doubletake-gui
    } finally {
        $env:DOUBLETAKE_PREVIEW_DIALOGS, $env:DOUBLETAKE_LANG = $savedPreview, $savedLang
    }
    return
}

if ($Test) {
    go test ./...
    return
}

New-Item -ItemType Directory -Force -Path "bin" | Out-Null

if (-not $Version) {
    $Version = (git describe --tags --always --dirty 2>$null)
    if (-not $Version) {
        $Version = "dev"
    }
}

$ldflags = ""
if ($Release) {
    $ldflags = "-s -w"
}

# The desktop app records this version when it installs itself.
$guiLdflags = "$ldflags -X main.version=$Version -H windowsgui".Trim()

if ($ldflags) {
    go build -ldflags $guiLdflags -o "bin\doubletake.exe" ".\cmd\doubletake-gui"
    go build -ldflags $ldflags -o "bin\doubletake-cli.exe" ".\cmd\doubletake"
    go build -ldflags $ldflags -o "bin\doubletake-ctl.exe" ".\cmd\doubletake-ctl"
    go build -ldflags $ldflags -o "bin\doubletake-test-receiver.exe" ".\cmd\doubletake-test-receiver"
} else {
    go build -ldflags $guiLdflags -o "bin\doubletake.exe" ".\cmd\doubletake-gui"
    go build -o "bin\doubletake-cli.exe" ".\cmd\doubletake"
    go build -o "bin\doubletake-ctl.exe" ".\cmd\doubletake-ctl"
    go build -o "bin\doubletake-test-receiver.exe" ".\cmd\doubletake-test-receiver"
}
