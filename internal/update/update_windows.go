//go:build windows

package update

import (
	"bytes"
	"context"
	"crypto/rand"
	"debug/pe"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	// PrintVersionFlag makes doubletake.exe print its version and exit. The
	// updater runs a download with it before installing it.
	PrintVersionFlag = "--print-version"
	// TokenFlag starts an updated doubletake.exe that must report, through
	// the named event the token identifies, that its window came up.
	TokenFlag = "--update-token="
	// FailedFlag restarts the previous version after an update to the
	// version given did not start; it tells the user what happened.
	FailedFlag = "--update-failed="

	stateKey     = `Software\DoubleTake\Update`
	failedValue  = "FailedVersion"
	eventPrefix  = `Local\DoubleTakeUpdate-`
	tokenLength  = 16
	printTimeout = 20 * time.Second
)

// VerifyExecutable checks a downloaded program before it is installed: it
// must be a Windows program for this computer's processor and, when
// wantVersion is set, report exactly that version when started with
// PrintVersionFlag. A file that does not even start is caught here, while
// the installed version is still untouched.
func VerifyExecutable(ctx context.Context, path, wantVersion string) error {
	file, err := pe.Open(path)
	if err != nil {
		return fmt.Errorf("check %s: not a Windows program: %w", path, err)
	}
	machine := file.FileHeader.Machine
	file.Close()
	want, ok := map[string]uint16{
		"amd64": pe.IMAGE_FILE_MACHINE_AMD64,
		"arm64": pe.IMAGE_FILE_MACHINE_ARM64,
		"386":   pe.IMAGE_FILE_MACHINE_I386,
	}[runtime.GOARCH]
	if ok && machine != want {
		return fmt.Errorf("check %s: built for another processor (machine 0x%x)", path, machine)
	}
	if wantVersion == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, printTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, PrintVersionFlag)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("check the downloaded DoubleTake: it did not run: %w", err)
	}
	if got := strings.TrimSpace(out.String()); got != wantVersion {
		return fmt.Errorf("check the downloaded DoubleTake: it reports version %q, the release is %q", got, wantVersion)
	}
	return nil
}

// HealthCheck waits for an updated DoubleTake to report that it started.
type HealthCheck struct {
	token string
	event windows.Handle
}

// NewHealthCheck creates the event an updated process signals.
func NewHealthCheck() (*HealthCheck, error) {
	raw := make([]byte, tokenLength)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(raw)
	name, err := windows.UTF16PtrFromString(eventPrefix + token)
	if err != nil {
		return nil, err
	}
	event, err := windows.CreateEvent(nil, 1, 0, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		// Someone else made this event first; it cannot be trusted.
		windows.CloseHandle(event)
		return nil, errors.New("create update event: the name is already in use")
	}
	if err != nil {
		return nil, fmt.Errorf("create update event: %w", err)
	}
	return &HealthCheck{token: token, event: event}, nil
}

// Arg is the command-line argument that hands the check to the new process.
func (h *HealthCheck) Arg() string { return TokenFlag + h.token }

// Close releases the event.
func (h *HealthCheck) Close() { windows.CloseHandle(h.event) }

// Wait returns nil once the process started with Arg reports that it is
// up. It fails when the process exits first or nothing arrives in time.
func (h *HealthCheck) Wait(exited <-chan struct{}, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		event, err := windows.WaitForSingleObject(h.event, 200)
		if err != nil {
			return fmt.Errorf("wait for the updated DoubleTake: %w", err)
		}
		if event == windows.WAIT_OBJECT_0 {
			return nil
		}
		select {
		case <-exited:
			// It may have signalled just before exiting on purpose.
			if event, _ := windows.WaitForSingleObject(h.event, 0); event == windows.WAIT_OBJECT_0 {
				return nil
			}
			return errors.New("the updated DoubleTake closed while starting")
		default:
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the updated DoubleTake did not open its window within %s", timeout)
		}
	}
}

// SignalHealthy tells the updater that started this process with TokenFlag
// that the window is up. It does nothing for a normal start.
func SignalHealthy(args []string) {
	token := argValue(args, TokenFlag)
	if len(token) != 2*tokenLength {
		return
	}
	if _, err := hex.DecodeString(token); err != nil {
		return
	}
	name, err := windows.UTF16PtrFromString(eventPrefix + token)
	if err != nil {
		return
	}
	event, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
	if err != nil {
		return
	}
	_ = windows.SetEvent(event)
	windows.CloseHandle(event)
}

// InProgress reports whether this process was started by an update that is
// still being checked, so the files it replaced must stay for a rollback.
func InProgress(args []string) bool { return argValue(args, TokenFlag) != "" }

// FailedArg returns the version an update rolled back from, if this
// process is the restarted previous version.
func FailedArg(args []string) string {
	value := argValue(args, FailedFlag)
	if _, ok := parseVersion(value); !ok {
		return ""
	}
	return value
}

func argValue(args []string, flag string) string {
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, flag); ok {
			return value
		}
	}
	return ""
}

// RecordFailed remembers a version that did not start, so it is not
// offered again. A later release is offered as usual.
func RecordFailed(version string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, stateKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetStringValue(failedValue, version)
}

// Failed returns the version recorded by RecordFailed, or "".
func Failed() string {
	key, err := registry.OpenKey(registry.CURRENT_USER, stateKey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	value, _, err := key.GetStringValue(failedValue)
	if err != nil {
		return ""
	}
	return value
}
