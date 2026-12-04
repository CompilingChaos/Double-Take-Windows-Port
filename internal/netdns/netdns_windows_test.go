//go:build windows

package netdns

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The elevated scripts must be fixed text: no Go formatting is applied to
// them, so no value from outside can end up inside.
func TestElevatedScriptsAreConstantAndParse(t *testing.T) {
	exe, err := powershellPath()
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"enable": enableScript, "disable": disableScript} {
		script := elevatedScript(body)
		if !strings.HasPrefix(strings.TrimSpace(script), "$ErrorActionPreference = 'Stop'\n$env:PSModulePath = [IO.Path]::Combine(") {
			t.Errorf("%s script does not reset PSModulePath before anything else", name)
		}
		// Parse only; nothing in the script runs.
		check := "$errors = $null; [void][System.Management.Automation.Language.Parser]::ParseInput($env:DT_SCRIPT, [ref]$null, [ref]$errors); $errors | ForEach-Object { $_.Message }; exit $errors.Count"
		cmd := exec.Command(exe, "-NoProfile", "-NonInteractive", "-Command", check)
		cmd.Env = append(os.Environ(), "DT_SCRIPT="+script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s script does not parse: %v\n%s", name, err, out)
		}
	}
}

// A module planted in a user-writable module folder must not replace the
// cmdlets the elevated scripts call. The prelude runs unelevated here with
// a planted Microsoft.PowerShell.Management that would print PLANTED.
func TestPreludeIgnoresPlantedModules(t *testing.T) {
	exe, err := powershellPath()
	if err != nil {
		t.Fatal(err)
	}
	modules := t.TempDir()
	planted := filepath.Join(modules, "Microsoft.PowerShell.Management")
	if err := os.MkdirAll(planted, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := "function Join-Path { 'PLANTED' }\nfunction Test-Path { 'PLANTED' }\nfunction New-Item { 'PLANTED' }\nExport-ModuleMember -Function *\n"
	if err := os.WriteFile(filepath.Join(planted, "Microsoft.PowerShell.Management.psm1"), []byte(fake), 0o644); err != nil {
		t.Fatal(err)
	}
	script := scriptPrelude + "\n[string] (Test-Path -LiteralPath $env:SystemRoot)\n(Get-Command Test-Path).Module.ModuleBase\n"
	cmd := exec.Command(exe, "-NoProfile", "-NonInteractive", "-EncodedCommand", encodeScript(script))
	cmd.Env = append(os.Environ(), "PSModulePath="+modules)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run prelude: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "PLANTED") || !strings.Contains(strings.ToLower(string(out)), `system32\windowspowershell\v1.0`) {
		t.Fatalf("the prelude used a planted module:\n%s", out)
	}
}

// TestReadsTheSameAdaptersAsPowerShell compares the Windows API read with
// what the cmdlets report. It only reads.
func TestReadsTheSameAdaptersAsPowerShell(t *testing.T) {
	if os.Getenv("DOUBLETAKE_DNS_READ_TEST") == "" {
		t.Skip("set DOUBLETAKE_DNS_READ_TEST=1 to compare this computer's DNS settings with PowerShell (read-only)")
	}
	adapters, err := connectedAdapters()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := powershellPath()
	if err != nil {
		t.Fatal(err)
	}
	script := scriptPrelude + `
[Console]::OutputEncoding = [Text.Encoding]::UTF8
$result = @(Get-ConnectedAdapters | ForEach-Object {
    $v4 = @((Get-DnsClientServerAddress -InterfaceIndex $_.InterfaceIndex -AddressFamily IPv4 -ErrorAction SilentlyContinue).ServerAddresses)
    [pscustomobject]@{ Index = $_.InterfaceIndex; Alias = $_.InterfaceAlias; V4 = @($v4) }
})
ConvertTo-Json -InputObject $result -Compress -Depth 4
`
	out, err := exec.Command(exe, "-NoProfile", "-NonInteractive", "-EncodedCommand", encodeScript(script)).Output()
	if err != nil {
		t.Fatal(err)
	}
	var want []struct {
		Index int
		Alias string
		V4    []string
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(string(out), "\ufeff"))), &want); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(want) != len(adapters) {
		t.Fatalf("Windows API found %d connected adapters, PowerShell %d:\napi=%+v\nps=%+v", len(adapters), len(want), adapters, want)
	}
	for _, w := range want {
		i := slices.IndexFunc(adapters, func(a adapter) bool { return a.Index == w.Index })
		if i < 0 {
			t.Fatalf("adapter %d (%s) missing from the Windows API read", w.Index, w.Alias)
		}
		var v4 []string
		for _, server := range adapters[i].Current {
			if !strings.Contains(server, ":") {
				v4 = append(v4, server)
			}
		}
		if !slices.Equal(v4, w.V4) {
			t.Errorf("adapter %s: API IPv4 servers %v, PowerShell %v", w.Alias, v4, w.V4)
		}
		t.Logf("%s (%d): %v", adapters[i].Alias, adapters[i].Index, adapters[i].Current)
	}
	state, err := Status(t.Context())
	t.Logf("state=%v err=%v", state, err)
}

// runMockedScript runs prelude + setup + body with the network cmdlets
// replaced by functions that print what they would do. Backups live under a
// throwaway HKCU key, so nothing needs administrator rights and no real
// setting changes.
func runMockedScript(t *testing.T, setup, body string) (string, string) {
	t.Helper()
	exe, err := powershellPath()
	if err != nil {
		t.Fatal(err)
	}
	testRoot := `HKCU:\Software\DoubleTakeNetdnsTest` + strings.ReplaceAll(t.Name(), "/", "_")
	mocks := `
$errorRoot = '` + testRoot + `'
$root = '` + testRoot + `\CloudflareDNS'
if (Microsoft.PowerShell.Management\Test-Path -LiteralPath $errorRoot) { Microsoft.PowerShell.Management\Remove-Item -LiteralPath $errorRoot -Recurse -Force }
$static = @{}
$up = @()
$present = @()
function Get-StaticServers([string] $guid, [string] $stack) { "$($static["$($guid.ToUpper())|$stack"])" }
function Test-Path { [CmdletBinding()] param([string] $LiteralPath)
    if ($LiteralPath -like 'HKLM:\SYSTEM\*') { return $true }
    Microsoft.PowerShell.Management\Test-Path -LiteralPath $LiteralPath }
function Set-ItemProperty { [CmdletBinding()] param([string] $LiteralPath, [string] $Name, [string] $Type, $Value)
    if ($LiteralPath -notlike 'HKLM:\SYSTEM\*') { throw "unexpected write to $LiteralPath" }
    "REGISTRY $(($LiteralPath -split '\\')[4]) $(($LiteralPath -split '\\')[-1].ToUpper()) [$Value]" }
function Get-NetAdapter { [CmdletBinding()] param([switch] $IncludeHidden) $present }
function Get-NetIPConfiguration { $up }
function Get-DnsClientServerAddress { [CmdletBinding()] param([int] $InterfaceIndex, [string] $AddressFamily)
    [pscustomobject]@{ ServerAddresses = @($servers[$InterfaceIndex]) } }
function Set-DnsClientServerAddress { [CmdletBinding()] param([int] $InterfaceIndex, [switch] $ResetServerAddresses, [string[]] $ServerAddresses)
    if ($ResetServerAddresses) { "RESET $InterfaceIndex" } else { "SET $InterfaceIndex [$($ServerAddresses -join ',')]" } }
function Get-Command { [CmdletBinding()] param([string] $Name) $null }
function Clear-DnsClientCache { }
`
	script := scriptPrelude + mocks + setup + scriptStart + body + scriptEnd
	cmd := exec.Command(exe, "-NoProfile", "-NonInteractive", "-EncodedCommand", encodeScript(script))
	out, runErr := cmd.CombinedOutput()
	check := exec.Command(exe, "-NoProfile", "-NonInteractive", "-Command",
		`$k=$env:DT_KEY; if (Test-Path $k) { Get-ChildItem $k -Recurse | ForEach-Object { $_.PSChildName; $p = Get-ItemProperty $_.PSPath; foreach ($n in $_.Property) { "  $n=$($p.$n)" } }; (Get-ItemProperty $k).LastDNSError; Remove-Item $k -Recurse -Force } else { 'NO KEY' }`)
	check.Env = append(os.Environ(), "DT_KEY="+testRoot)
	left, err := check.CombinedOutput()
	if err != nil {
		t.Fatalf("read test key: %v\n%s", err, left)
	}
	if runErr != nil {
		t.Fatalf("script failed: %v\n%s\nregistry:\n%s", runErr, out, left)
	}
	return strings.ReplaceAll(string(out), "\r\n", "\n"), strings.ReplaceAll(string(left), "\r\n", "\n")
}

const (
	guidWLAN   = "{11111111-1111-1111-1111-111111111111}"
	guidDock   = "{22222222-2222-2222-2222-222222222222}"
	guidVPN    = "{33333333-3333-3333-3333-333333333333}"
	guidManual = "{44444444-4444-4444-4444-444444444444}"
	guidSecond = "{55555555-5555-5555-5555-555555555555}"
)

func TestDisableRestoresOnlyWhatItSwitched(t *testing.T) {
	setup := `
function Save([string] $guid, [string] $v4, [string] $v6) {
    $k = "$root\Adapters\$guid"
    Microsoft.PowerShell.Management\New-Item -Path $k -Force | Out-Null
    New-ItemProperty -LiteralPath $k -Name StaticV4 -Value $v4 | Out-Null
    New-ItemProperty -LiteralPath $k -Name StaticV6 -Value $v6 | Out-Null
}
# WLAN: switched by DoubleTake, connected, had a static server before.
Save '` + guidWLAN + `' '192.168.1.10' ''
$static['` + guidWLAN + `|Tcpip'] = '1.1.1.1,1.0.0.1'
# Dock Ethernet: switched while docked, now not present; was automatic.
Save '` + guidDock + `' '' ''
$static['` + guidDock + `|Tcpip'] = '1.1.1.1,1.0.0.1'
$static['` + guidDock + `|Tcpip6'] = '2606:4700:4700::1111,2606:4700:4700::1001'
# Manual: switched, then set to 8.8.8.8 by hand in Windows Settings.
Save '` + guidManual + `' '' ''
$static['` + guidManual + `|Tcpip'] = '8.8.8.8'
# Second: the user's own list had Cloudflare second; it comes back whole.
Save '` + guidSecond + `' '8.8.8.8,1.1.1.1' ''
$static['` + guidSecond + `|Tcpip'] = '1.1.1.1,1.0.0.1'
# A key that is not a GUID is dropped without touching anything.
Microsoft.PowerShell.Management\New-Item -Path "$root\Adapters\junk" -Force | Out-Null
# VPN: lists Cloudflare but DoubleTake never switched it (no backup).
$static['` + guidVPN + `|Tcpip'] = '1.1.1.1'
$present = @(
    [pscustomobject]@{ ifIndex = 20; InterfaceGuid = '` + guidWLAN + `' },
    [pscustomobject]@{ ifIndex = 30; InterfaceGuid = '` + guidVPN + `' },
    [pscustomobject]@{ ifIndex = 40; InterfaceGuid = '` + guidManual + `' },
    [pscustomobject]@{ ifIndex = 50; InterfaceGuid = '` + guidSecond + `' }
)
`
	out, left := runMockedScript(t, setup, disableScript)
	for _, want := range []string{
		"RESET 20\nSET 20 [192.168.1.10]\n",
		"REGISTRY Tcpip " + guidDock + " []\n",
		"REGISTRY Tcpip6 " + guidDock + " []\n",
		"RESET 50\nSET 50 [8.8.8.8,1.1.1.1]\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{" 30", " 40", guidVPN, guidManual} {
		if strings.Contains(out, unwanted) {
			t.Errorf("touched an adapter it should leave alone (%q):\n%s", unwanted, out)
		}
	}
	if strings.TrimSpace(left) != "NO KEY" {
		t.Errorf("backups left after a successful restore:\n%s", left)
	}
}

func TestEnableKeepsExistingBackupsAndRefreshesStaleOnes(t *testing.T) {
	setup := `
function Save([string] $guid, [string] $v4) {
    $k = "$root\Adapters\$guid"
    Microsoft.PowerShell.Management\New-Item -Path $k -Force | Out-Null
    New-ItemProperty -LiteralPath $k -Name StaticV4 -Value $v4 | Out-Null
    New-ItemProperty -LiteralPath $k -Name StaticV6 -Value '' | Out-Null
}
# WLAN was switched earlier and is still on Cloudflare: its backup must stay.
Save '` + guidWLAN + `' '192.168.1.10'
# Manual was switched earlier, then set to 8.8.8.8 by hand: the backup must
# now hold 8.8.8.8, not the old value.
Save '` + guidManual + `' '9.9.9.9'
$static['` + guidManual + `|Tcpip'] = '8.8.8.8'
# Dock is new and automatic.
$servers = @{ 20 = @('1.1.1.1', '1.0.0.1'); 40 = @('8.8.8.8'); 60 = @('192.168.178.1') }
function Adapter([int] $index, [string] $guid) {
    [pscustomobject]@{ InterfaceIndex = $index; IPv4DefaultGateway = 'gw'; NetAdapter = [pscustomobject]@{ Status = 'Up'; InterfaceGuid = $guid } }
}
$up = @((Adapter 20 '` + guidWLAN + `'), (Adapter 40 '` + guidManual + `'), (Adapter 60 '` + guidDock + `'))
`
	out, left := runMockedScript(t, setup, enableScript)
	if strings.Contains(out, "SET 20") {
		t.Errorf("switched an adapter already on Cloudflare:\n%s", out)
	}
	for _, want := range []string{"SET 40 [1.1.1.1,1.0.0.1,2606:4700:4700::1111,2606:4700:4700::1001]", "SET 60 ["} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, want := range []string{guidWLAN, guidManual, guidDock} {
		if !strings.Contains(left, want) {
			t.Errorf("backup for %s missing:\n%s", want, left)
		}
	}
	for _, want := range []string{
		guidWLAN + "\n  StaticV4=192.168.1.10\n",
		guidManual + "\n  StaticV4=8.8.8.8\n",
		guidDock + "\n  StaticV4=\n",
	} {
		if !strings.Contains(left, want) {
			t.Errorf("backup %q missing:\n%s", want, left)
		}
	}
}

func TestFailedScriptStoresItsError(t *testing.T) {
	exe, err := powershellPath()
	if err != nil {
		t.Fatal(err)
	}
	key := `HKCU:\Software\DoubleTakeNetdnsTestError`
	script := scriptPrelude + "\n$errorRoot = '" + key + "'\n" + scriptStart + "\nthrow 'adapter is busy'\n" + scriptEnd
	cmd := exec.Command(exe, "-NoProfile", "-NonInteractive", "-EncodedCommand", encodeScript(script))
	if err := cmd.Run(); err == nil {
		t.Fatal("a failing script exited 0")
	}
	read := exec.Command(exe, "-NoProfile", "-NonInteractive", "-Command",
		`$v = (Get-ItemProperty -LiteralPath $env:DT_KEY).LastDNSError; Remove-Item -LiteralPath $env:DT_KEY -Recurse -Force; $v`)
	read.Env = append(os.Environ(), "DT_KEY="+key)
	out, err := read.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "adapter is busy") {
		t.Fatalf("stored error = %q (%v), want the thrown message", out, err)
	}
}
