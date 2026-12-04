//go:build windows || (linux && cgo && desktop)

package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"sync"
	"time"

	"doubletake/internal/airplay"
	"doubletake/internal/daemon"
	"doubletake/internal/netdns"
	"doubletake/internal/update"
)

// dnsRefreshInterval is how often the Cloudflare DNS button rereads the
// adapters, so a change made in Windows Settings or a new network shows up.
// Reading is a Windows API call and a registry lookup, so it is cheap.
const dnsRefreshInterval = 15 * time.Second

type freezeHook interface {
	ArmedState() (string, bool)
	Arm(target string, frozen bool) error
	Disarm(target string)
}

//go:embed icon-ui.png
var appIcon []byte

type backend struct {
	daemon        *daemon.Daemon
	hook          freezeHook
	focusedFreeze freezeArm
	mu            sync.RWMutex
	err           string
	dns           netdns.State
	// dnsMu serializes reading and changing the DNS servers.
	dnsMu sync.Mutex
	// update is the newer release found on GitHub, if any; release holds
	// its details. Both are guarded by mu.
	update  updateInfo
	release *update.Release
	// staged is a downloaded and checked update waiting to be installed
	// once the window has closed; closeWindow closes it. Guarded by mu.
	staged      *stagedUpdate
	closeWindow func()
}

// updateInfo is what the window shows about a newer release.
type updateInfo struct {
	// Version is the newer release, or "" when there is none.
	Version string
	// CanInstall is true for an installed copy, which updates itself; a
	// portable copy only opens the release page.
	CanInstall bool
}

// stagedUpdate is a verified download ready to replace the installed files.
type stagedUpdate struct {
	version string
	// files maps a file name in the install folder to its download.
	files map[string]string
}

// setCloseWindow registers how the update closes the window.
func (b *backend) setCloseWindow(close func()) {
	b.mu.Lock()
	b.closeWindow = close
	b.mu.Unlock()
}

// takeStaged returns the update to install after the window closed.
func (b *backend) takeStaged() *stagedUpdate {
	b.mu.Lock()
	defer b.mu.Unlock()
	staged := b.staged
	b.staged = nil
	return staged
}

type snapshot struct {
	Status            daemon.Response
	Devices           []daemon.DeviceInfo
	FreezeArmedTarget string
	FreezeArmedAction bool
	SystemMessage     string
	CloudflareDNS     netdns.State
	Update            updateInfo
}

func (b *backend) setError(err error) {
	if err == nil {
		return
	}
	b.mu.Lock()
	b.err = err.Error()
	b.mu.Unlock()
}

func (b *backend) systemMessage() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.err
}

func (b *backend) state() snapshot {
	status := b.daemon.Execute(daemon.Request{Cmd: "status"})
	devices := b.daemon.Execute(daemon.Request{Cmd: "devices"})
	target, frozen := b.freezeControl().ArmedState()
	b.mu.RLock()
	dns, available := b.dns, b.update
	b.mu.RUnlock()
	return snapshot{Status: status, Devices: devices.Devices, FreezeArmedTarget: target, FreezeArmedAction: frozen, SystemMessage: b.systemMessage(), CloudflareDNS: dns, Update: available}
}

// refreshDNS rereads whether this computer resolves names through Cloudflare.
func (b *backend) refreshDNS(ctx context.Context) {
	b.dnsMu.Lock()
	defer b.dnsMu.Unlock()
	state, _ := netdns.Status(ctx)
	if ctx.Err() != nil {
		return
	}
	b.mu.Lock()
	b.dns = state
	b.mu.Unlock()
}

// setCloudflareDNS switches the connected network adapters to Cloudflare's
// resolvers, or back to their previous servers. Windows asks for approval.
func (b *backend) setCloudflareDNS(enable bool) daemon.Response {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	err := func() error {
		b.dnsMu.Lock()
		defer b.dnsMu.Unlock()
		if enable {
			return netdns.Enable(ctx)
		}
		return netdns.Disable(ctx)
	}()
	b.refreshDNS(ctx)
	if err != nil {
		return daemon.Response{Error: dnsErrorMessage(err)}
	}
	return daemon.Response{OK: true}
}

func dnsErrorMessage(err error) string {
	german := uiLocale() == "de"
	switch {
	case errors.Is(err, netdns.ErrDeclined):
		if german {
			return "DNS wurde nicht geändert, weil die Administratorfreigabe abgelehnt wurde."
		}
		return "DNS was not changed because administrator permission was declined."
	case errors.Is(err, netdns.ErrNoAdapter):
		if german {
			return "DNS wurde nicht geändert, weil kein verbundener Netzwerkadapter gefunden wurde."
		}
		return "DNS was not changed because no connected network adapter was found."
	case errors.Is(err, netdns.ErrNotApplied):
		if german {
			return "Windows hat die DNS-Änderung nicht übernommen. Prüfe die DNS-Einstellungen des Netzwerkadapters."
		}
		return "Windows did not apply the DNS change. Check the network adapter's DNS settings."
	}
	if german {
		return "DNS konnte nicht geändert werden: " + err.Error()
	}
	return "Could not change DNS: " + err.Error()
}

func (b *backend) connect(target string, port int, deviceID string) daemon.Response {
	return b.daemon.Execute(daemon.Request{Cmd: "connect", Target: target, Port: port, DeviceID: deviceID, StartMuted: true})
}

func (b *backend) submitCredential(target, credential string) daemon.Response {
	return b.daemon.Execute(daemon.Request{Cmd: "connect", Target: target, Pin: credential})
}

func (b *backend) disconnect(target string) daemon.Response {
	b.disarmFreeze(target)
	return b.daemon.Execute(daemon.Request{Cmd: "disconnect", Target: target})
}

func (b *backend) setFrozen(target string, frozen bool) daemon.Response {
	cmd := "unfreeze"
	if frozen {
		cmd = "freeze"
	}
	return b.daemon.Execute(daemon.Request{Cmd: cmd, Target: target})
}

func (b *backend) armFreeze(target string, frozen bool) error {
	status := b.daemon.Execute(daemon.Request{Cmd: "status"})
	for _, stream := range status.Streams {
		if stream.DeviceIP == target && stream.State == daemon.StateStreaming && stream.Frozen != frozen {
			return b.freezeControl().Arm(target, frozen)
		}
	}
	if uiLocale() == "de" {
		return fmt.Errorf("Übertragung zu %s ist noch nicht bereit", target)
	}
	return fmt.Errorf("stream to %s is not ready to change freeze state", target)
}

func (b *backend) setVolume(target string, volume int) daemon.Response {
	return b.daemon.Execute(daemon.Request{Cmd: "volume", Target: target, Volume: &volume})
}

func (b *backend) setMuted(target string, muted bool) daemon.Response {
	cmd := "unmute"
	if muted {
		cmd = "mute"
	}
	return b.daemon.Execute(daemon.Request{Cmd: cmd, Target: target})
}

func (b *backend) freezeControl() freezeHook {
	if b.hook != nil {
		return b.hook
	}
	return &b.focusedFreeze
}

func (b *backend) disarmFreeze(target string) {
	b.freezeControl().Disarm(target)
}

func (b *backend) applyArmedFreeze(target string, frozen bool) {
	response := b.setFrozen(target, frozen)
	if response.OK {
		return
	}
	if uiLocale() == "de" {
		b.setError(fmt.Errorf("Einfrierzustand für %s konnte nicht geändert werden: %s", target, response.Error))
	} else {
		b.setError(fmt.Errorf("change freeze state for %s: %s", target, response.Error))
	}
}

func (b *backend) focusedEnter() {
	if target, frozen := b.focusedFreeze.take(); target != "" {
		b.applyArmedFreeze(target, frozen)
	}
}

func newBackend(socketPath string) (*backend, error) {
	d, err := daemon.New(daemon.Config{
		SocketPath:  socketPath,
		CredFile:    airplay.DefaultCredentialsPath(),
		CredBackend: "file",
		FPS:         30,
		HWAccel:     "auto",
		VideoCodec:  airplay.VideoCodecAuto,
		ShowCursor:  true,
	})
	if err != nil {
		return nil, err
	}
	return &backend{daemon: d}, nil
}

func (b *backend) start() func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	b.startUpdateChecks(ctx)
	go func() {
		ticker := time.NewTicker(dnsRefreshInterval)
		defer ticker.Stop()
		for {
			b.refreshDNS(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	go func() {
		defer close(done)
		if err := b.daemon.Run(ctx); err != nil && ctx.Err() == nil {
			if uiLocale() == "de" {
				b.setError(fmt.Errorf("Hintergrunddienst wurde beendet: %w", err))
			} else {
				b.setError(fmt.Errorf("background service stopped: %w", err))
			}
		}
	}()
	return func() {
		cancel()
		b.daemon.Shutdown()
		<-done
	}
}
