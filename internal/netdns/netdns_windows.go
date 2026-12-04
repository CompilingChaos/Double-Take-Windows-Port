//go:build windows

package netdns

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Security model
//
// Changing DNS servers needs administrator rights. DoubleTake never elevates
// itself; it asks Windows to run the Microsoft-signed PowerShell from the
// system directory with one of the two fixed scripts below. Nothing from the
// user's profile, the environment, the network or a file is spliced into
// them, so there is nothing to inject into the elevated process:
//
//   - The scripts are constants, passed with -EncodedCommand.
//   - -NoProfile skips profile scripts, and the first statements point
//     PSModulePath at the system module folder only, before any cmdlet runs,
//     so a module planted in a user-writable folder cannot shadow a cmdlet.
//     The path is built with a .NET call: even Join-Path is a cmdlet that
//     would be loaded from the user's module folders.
//   - The previous settings are saved by the elevated script itself under
//     HKLM\SOFTWARE\DoubleTake\CloudflareDNS, which only administrators can
//     write. Restoring reads them back from there and accepts only values
//     that parse as IP addresses.
//   - Cloudflare is used over DNS over HTTPS where Windows supports it, with
//     plaintext fallback switched off, so lookups are encrypted.
//
// Reading the state needs no PowerShell: the adapters come from
// GetAdaptersAddresses, and whether DoubleTake changed anything comes from
// the backup key.

// backupKey is where the elevated scripts keep what they changed, relative
// to HKEY_LOCAL_MACHINE. It exists exactly while DoubleTake has DNS
// settings to restore.
const backupKey = `SOFTWARE\DoubleTake\CloudflareDNS`

// errorKey holds LastDNSError, the message of the last elevated script that
// failed, so the user sees why rather than an exit code.
const errorKey = `SOFTWARE\DoubleTake`

// scriptPrelude runs first in every script DoubleTake hands to PowerShell.
// It must not call any cmdlet before PSModulePath is reset.
const scriptPrelude = `
$ErrorActionPreference = 'Stop'
$env:PSModulePath = [IO.Path]::Combine([Environment]::SystemDirectory, 'WindowsPowerShell\v1.0\Modules')
$cloudflare = @('1.1.1.1', '1.0.0.1', '2606:4700:4700::1111', '2606:4700:4700::1001')
$dohTemplate = 'https://cloudflare-dns.com/dns-query'
$root = 'HKLM:\SOFTWARE\DoubleTake\CloudflareDNS'
$errorRoot = 'HKLM:\SOFTWARE\DoubleTake'
function New-KeyIfMissing([string] $path) {
    # New-Item -Force on an existing registry key deletes everything in it.
    if (-not (Test-Path -LiteralPath $path)) { New-Item -Path $path -Force | Out-Null }
}
function Get-ConnectedAdapters {
    @(Get-NetIPConfiguration | Where-Object {
        ($_.IPv4DefaultGateway -or $_.IPv6DefaultGateway) -and $_.NetAdapter.Status -eq 'Up'
    })
}
function Get-StaticServers([string] $guid, [string] $stack) {
    $path = "HKLM:\SYSTEM\CurrentControlSet\Services\$stack\Parameters\Interfaces\$guid"
    "$((Get-ItemProperty -LiteralPath $path -Name NameServer -ErrorAction SilentlyContinue).NameServer)"
}
function Test-UsesCloudflare([int] $index) {
    $v4 = @((Get-DnsClientServerAddress -InterfaceIndex $index -AddressFamily IPv4 -ErrorAction SilentlyContinue).ServerAddresses)
    $v4.Count -gt 0 -and $cloudflare -contains $v4[0]
}
`

// scriptStart and scriptEnd wrap every elevated script: a failure stores its
// message under errorKey and exits 1.
const (
	scriptStart = `
try {
if (Test-Path -LiteralPath $errorRoot) { Remove-ItemProperty -LiteralPath $errorRoot -Name LastDNSError -ErrorAction SilentlyContinue }
`
	scriptEnd = `
exit 0
} catch {
    $message = "$($_.Exception.Message) (script line $($_.InvocationInfo.ScriptLineNumber))"
    try {
        New-KeyIfMissing $errorRoot
        New-ItemProperty -LiteralPath $errorRoot -Name LastDNSError -PropertyType String -Value $message -Force | Out-Null
    } catch { }
    exit 1
}
`
)

// elevatedScript is the complete text PowerShell runs for one action.
func elevatedScript(body string) string {
	return scriptPrelude + scriptStart + body + scriptEnd
}

// enableScript runs elevated. Each adapter it switches gets a fresh backup
// of its own settings first; adapters already on Cloudflare are left alone,
// so switching on twice never overwrites a backup with Cloudflare.
const enableScript = `
$adapters = Get-ConnectedAdapters
if ($adapters.Count -eq 0) { exit 3 }
New-KeyIfMissing "$root\Adapters"
New-KeyIfMissing "$root\DoH"
foreach ($adapter in $adapters) {
    $index = $adapter.InterfaceIndex
    if (Test-UsesCloudflare $index) { continue }
    $guid = [string] $adapter.NetAdapter.InterfaceGuid
    $saved = "$root\Adapters\$guid"
    New-KeyIfMissing $saved
    New-ItemProperty -LiteralPath $saved -Name StaticV4 -PropertyType String -Value (Get-StaticServers $guid 'Tcpip') -Force | Out-Null
    New-ItemProperty -LiteralPath $saved -Name StaticV6 -PropertyType String -Value (Get-StaticServers $guid 'Tcpip6') -Force | Out-Null
    Set-DnsClientServerAddress -InterfaceIndex $index -ServerAddresses $cloudflare
}
if (Get-Command Set-DnsClientDohServerAddress -ErrorAction SilentlyContinue) {
    foreach ($server in $cloudflare) {
        $saved = "$root\DoH\" + $server.Replace(':', '_')
        $entry = Get-DnsClientDohServerAddress -ServerAddress $server -ErrorAction SilentlyContinue
        if (-not (Test-Path -LiteralPath $saved)) {
            New-Item -Path $saved -Force | Out-Null
            New-ItemProperty -LiteralPath $saved -Name Existed -PropertyType DWord -Value ([int] [bool] $entry) -Force | Out-Null
            if ($entry) {
                New-ItemProperty -LiteralPath $saved -Name AutoUpgrade -PropertyType DWord -Value ([int] $entry.AutoUpgrade) -Force | Out-Null
                New-ItemProperty -LiteralPath $saved -Name AllowFallbackToUdp -PropertyType DWord -Value ([int] $entry.AllowFallbackToUdp) -Force | Out-Null
            }
        }
        if ($entry) {
            Set-DnsClientDohServerAddress -ServerAddress $server -AutoUpgrade $true -AllowFallbackToUdp $false | Out-Null
        } else {
            Add-DnsClientDohServerAddress -ServerAddress $server -DohTemplate $dohTemplate -AutoUpgrade $true -AllowFallbackToUdp $false | Out-Null
        }
    }
}
Clear-DnsClientCache
`

// disableScript runs elevated. It walks the saved backups, not the present
// adapters, so it only touches adapters DoubleTake switched, and it also
// restores adapters that are unplugged or disabled right now. An adapter
// whose servers no longer include Cloudflare was changed by someone else
// since, and keeps that setting. Each backup is deleted once restored, so a
// failure leaves the rest for the next try.
const disableScript = `
function Get-ValidServers([string] $value) {
    @($value -split '[,; ]+' | Where-Object { $_ } | ForEach-Object {
        $ip = $null
        if ([System.Net.IPAddress]::TryParse($_, [ref] $ip)) { $ip.ToString() }
    })
}
function Test-ListsCloudflare([string] $value) {
    @($value -split '[,; ]+' | Where-Object { $cloudflare -contains $_ }).Count -gt 0
}
function Set-StaticServers([string] $guid, [string] $stack, [string[]] $servers) {
    $path = "HKLM:\SYSTEM\CurrentControlSet\Services\$stack\Parameters\Interfaces\$guid"
    if (Test-Path -LiteralPath $path) {
        Set-ItemProperty -LiteralPath $path -Name NameServer -Type String -Value (@($servers) -join ',')
    }
}
if (Test-Path -LiteralPath "$root\Adapters") {
    foreach ($entry in @(Get-ChildItem -LiteralPath "$root\Adapters")) {
        $parsed = [guid]::Empty
        if ([guid]::TryParse($entry.PSChildName, [ref] $parsed)) {
            $guid = $parsed.ToString('B')
            $current = (Get-StaticServers $guid 'Tcpip') + ',' + (Get-StaticServers $guid 'Tcpip6')
            if (Test-ListsCloudflare $current) {
                $previous = Get-ItemProperty -LiteralPath $entry.PSPath
                $v4 = @(Get-ValidServers $previous.StaticV4)
                $v6 = @(Get-ValidServers $previous.StaticV6)
                $restored = $false
                $adapter = @(Get-NetAdapter -IncludeHidden -ErrorAction SilentlyContinue | Where-Object { [string] $_.InterfaceGuid -eq $guid }) | Select-Object -First 1
                if ($adapter) {
                    try {
                        Set-DnsClientServerAddress -InterfaceIndex $adapter.ifIndex -ResetServerAddresses
                        if (($v4.Count + $v6.Count) -gt 0) { Set-DnsClientServerAddress -InterfaceIndex $adapter.ifIndex -ServerAddresses ($v4 + $v6) }
                        $restored = $true
                    } catch { }
                }
                if (-not $restored) {
                    # Not present or disabled: Windows keeps its settings in
                    # the registry and applies them when it comes back.
                    Set-StaticServers $guid 'Tcpip' $v4
                    Set-StaticServers $guid 'Tcpip6' $v6
                }
            }
        }
        Remove-Item -LiteralPath $entry.PSPath -Recurse -Force
    }
}
if ((Test-Path -LiteralPath "$root\DoH") -and (Get-Command Set-DnsClientDohServerAddress -ErrorAction SilentlyContinue)) {
    foreach ($server in $cloudflare) {
        $saved = "$root\DoH\" + $server.Replace(':', '_')
        if (-not (Test-Path -LiteralPath $saved)) { continue }
        $previous = Get-ItemProperty -LiteralPath $saved
        if ($previous.Existed -eq 1) {
            Set-DnsClientDohServerAddress -ServerAddress $server -AutoUpgrade ([bool] $previous.AutoUpgrade) -AllowFallbackToUdp ([bool] $previous.AllowFallbackToUdp) | Out-Null
        } elseif (Get-DnsClientDohServerAddress -ServerAddress $server -ErrorAction SilentlyContinue) {
            Remove-DnsClientDohServerAddress -ServerAddress $server | Out-Null
        }
        Remove-Item -LiteralPath $saved -Recurse -Force
    }
}
if (Test-Path -LiteralPath $root) { Remove-Item -LiteralPath $root -Recurse -Force }
if ((Test-Path -LiteralPath $errorRoot) -and -not (Get-ChildItem -LiteralPath $errorRoot)) { Remove-Item -LiteralPath $errorRoot -Force }
Clear-DnsClientCache
`

// exitNoAdapter is the elevated scripts' exit code for "no connected adapter".
const exitNoAdapter = 3

// Status reads whether DoubleTake has switched this computer to Cloudflare
// and whether every connected adapter uses it.
func Status(context.Context) (State, error) {
	adapters, err := connectedAdapters()
	if err != nil {
		return StateUnavailable, err
	}
	managed, err := hasBackup()
	if err != nil {
		return StateUnavailable, err
	}
	return stateOf(adapters, managed)
}

// hasBackup reports whether DoubleTake saved settings it has yet to restore.
func hasBackup() (bool, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, backupKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the saved DNS settings: %w", err)
	}
	key.Close()
	return true, nil
}

// Enable points every connected adapter at Cloudflare and turns on DNS over
// HTTPS for it. Windows asks the user for administrator approval.
func Enable(ctx context.Context) error {
	if err := runElevated(ctx, enableScript); err != nil {
		return err
	}
	if state, _ := Status(ctx); state != StateOn {
		return ErrNotApplied
	}
	return nil
}

// Disable restores the DNS settings saved by Enable. Windows asks the user
// for administrator approval.
func Disable(ctx context.Context) error {
	if err := runElevated(ctx, disableScript); err != nil {
		return err
	}
	managed, err := hasBackup()
	if err != nil {
		return err
	}
	if managed {
		return ErrNotApplied
	}
	return nil
}

// connectedAdapters lists the adapters that are up and have a default
// gateway, with the DNS servers Windows uses for each, in order.
func connectedAdapters() ([]adapter, error) {
	const flags = windows.GAA_FLAG_INCLUDE_GATEWAYS | windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST
	size := uint32(16 << 10)
	for range 8 {
		// uint64 elements keep the buffer aligned for the structures in it.
		buf := make([]uint64, (size+7)/8)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, flags, 0, first, &size)
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			continue
		}
		if errors.Is(err, windows.ERROR_NO_DATA) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read network adapters: %w", err)
		}
		var adapters []adapter
		for a := first; a != nil; a = a.Next {
			if a.OperStatus != windows.IfOperStatusUp || a.FirstGatewayAddress == nil {
				continue
			}
			index := a.IfIndex
			if index == 0 {
				index = a.Ipv6IfIndex
			}
			entry := adapter{Index: int(index), Alias: windows.UTF16PtrToString(a.FriendlyName)}
			for server := a.FirstDnsServerAddress; server != nil; server = server.Next {
				if ip := server.Address.IP(); ip != nil {
					entry.Current = append(entry.Current, ip.String())
				}
			}
			adapters = append(adapters, entry)
		}
		return adapters, nil
	}
	return nil, errors.New("read network adapters: the adapter list kept growing")
}

// powershellPath locates PowerShell through the Windows API rather than PATH
// or environment variables, which the user's profile can change.
func powershellPath() (string, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"), nil
}

func encodeScript(script string) string {
	units := utf16.Encode([]rune(script))
	raw := make([]byte, 2*len(units))
	for i, u := range units {
		binary.LittleEndian.PutUint16(raw[2*i:], u)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// shellExecuteInfo mirrors SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIcon        uintptr
	hProcess     windows.Handle
}

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
	swHide                = 0
)

var procShellExecuteExW = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

// runElevated runs one of the fixed scripts in an elevated, hidden
// PowerShell. Windows shows its UAC prompt first.
func runElevated(ctx context.Context, script string) error {
	exe, err := powershellPath()
	if err != nil {
		return err
	}
	params := "-NoProfile -NonInteractive -WindowStyle Hidden -EncodedCommand " + encodeScript(elevatedScript(script))
	started := time.Now()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err == nil {
		defer windows.CoUninitialize()
	}

	verb, _ := windows.UTF16PtrFromString("runas")
	file, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	args, err := windows.UTF16PtrFromString(params)
	if err != nil {
		return err
	}
	info := shellExecuteInfo{
		fMask:  seeMaskNoCloseProcess | seeMaskNoAsync,
		lpVerb: verb, lpFile: file, lpParameters: args, nShow: swHide,
	}
	info.cbSize = uint32(unsafe.Sizeof(info))
	if ok, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		if errors.Is(callErr, windows.ERROR_CANCELLED) {
			return ErrDeclined
		}
		return fmt.Errorf("start PowerShell as administrator: %w", callErr)
	}
	if info.hProcess == 0 {
		return errors.New("start PowerShell as administrator: no process was started")
	}
	defer windows.CloseHandle(info.hProcess)

	deadline := time.Now().Add(2 * time.Minute)
	for {
		event, err := windows.WaitForSingleObject(info.hProcess, 250)
		if err != nil {
			return fmt.Errorf("wait for PowerShell: %w", err)
		}
		if event == windows.WAIT_OBJECT_0 {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return errors.New("timed out waiting for Windows to change the DNS servers")
		}
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.hProcess, &code); err != nil {
		return fmt.Errorf("read PowerShell result: %w", err)
	}
	switch code {
	case 0:
		return nil
	case exitNoAdapter:
		return ErrNoAdapter
	default:
		if message := lastScriptError(started); message != "" {
			return fmt.Errorf("Windows could not change the DNS servers: %s", message)
		}
		return fmt.Errorf("Windows could not change the DNS servers (PowerShell exit code %d)", code)
	}
}

// lastScriptError returns the message the elevated script stored when it
// failed, if that run is the one that started at started.
func lastScriptError(started time.Time) string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, errorKey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	if info, err := key.Stat(); err != nil || info.ModTime().Before(started.Add(-2*time.Second)) {
		return ""
	}
	message, _, err := key.GetStringValue("LastDNSError")
	if err != nil {
		return ""
	}
	message = strings.Join(strings.Fields(message), " ")
	if runes := []rune(message); len(runes) > 400 {
		message = string(runes[:400]) + "…"
	}
	return message
}
