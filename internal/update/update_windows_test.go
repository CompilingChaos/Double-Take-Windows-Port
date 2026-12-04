//go:build windows

package update

import (
	"os"
	"testing"
	"time"
)

func TestHealthCheckSeesTheSignal(t *testing.T) {
	h, err := NewHealthCheck()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	running := make(chan struct{})
	if err := h.Wait(running, 300*time.Millisecond); err == nil {
		t.Fatal("Wait succeeded before any signal")
	}
	SignalHealthy([]string{"--other", h.Arg()})
	if err := h.Wait(running, time.Second); err != nil {
		t.Fatalf("Wait after the signal: %v", err)
	}
}

func TestHealthCheckFailsWhenTheProcessExits(t *testing.T) {
	h, err := NewHealthCheck()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	exited := make(chan struct{})
	close(exited)
	if err := h.Wait(exited, 10*time.Second); err == nil {
		t.Fatal("Wait succeeded for a process that exited without a signal")
	}
}

func TestSignalIgnoresMalformedTokens(t *testing.T) {
	// None of these may panic or signal anything.
	SignalHealthy(nil)
	SignalHealthy([]string{TokenFlag})
	SignalHealthy([]string{TokenFlag + `..\..\x`})
	SignalHealthy([]string{TokenFlag + "zz00000000000000000000000000000000"})
	if InProgress([]string{"--portable"}) || !InProgress([]string{TokenFlag + "ab"}) {
		t.Fatal("InProgress is wrong")
	}
	if FailedArg([]string{FailedFlag + "1.2.0"}) != "1.2.0" || FailedArg([]string{FailedFlag + "x; rm"}) != "" {
		t.Fatal("FailedArg is wrong")
	}
}

func TestVerifyExecutableChecksTheProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// This test binary is a program for this processor.
	if err := VerifyExecutable(t.Context(), self, ""); err != nil {
		t.Fatalf("this test binary was rejected: %v", err)
	}
	notProgram := t.TempDir() + `\doubletake.exe`
	if err := os.WriteFile(notProgram, []byte("MZ but not really"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyExecutable(t.Context(), notProgram, ""); err == nil {
		t.Fatal("a file that is not a program was accepted")
	}
}
