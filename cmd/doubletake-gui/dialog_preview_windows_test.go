//go:build windows

package main

import (
	"errors"
	"os"
	"testing"

	"doubletake/internal/install"
	"doubletake/internal/netdns"
)

// previewDialogsEnv turns on TestPreviewDialogs. It is off in normal test
// runs, because the test waits for a person to answer each dialog.
const previewDialogsEnv = "DOUBLETAKE_PREVIEW_DIALOGS"

// TestPreviewDialogs shows every dialog of installing, uninstalling and
// updating, one after another, with made-up details. Nothing is
// installed, removed or changed: only the dialogs are shown, and the
// choice made is logged. Run it with build.ps1 -PreviewDialogs; set
// DOUBLETAKE_LANG to en or de to pick the language.
func TestPreviewDialogs(t *testing.T) {
	if os.Getenv(previewDialogsEnv) == "" {
		t.Skip("set " + previewDialogsEnv + "=1 to click through the install dialogs")
	}
	saved := version
	version = previewVersion
	t.Cleanup(func() { version = saved })
	steps := previewDialogSteps()
	for i, step := range steps {
		t.Logf("%2d/%d  %s", i+1, len(steps), step.when)
		t.Logf("       chose: %s", step.d.show())
	}
}

// previewVersion is the version the preview pretends to be.
const previewVersion = "1.3.0"

type previewStep struct {
	when string
	d    dialog
}

// previewDialogSteps builds every dialog with made-up details. version
// must be previewVersion while it runs.
func previewDialogSteps() []previewStep {
	conflict := func(installed string) install.Conflict {
		return install.Conflict{InstalledVersion: installed, ThisVersion: previewVersion, Target: `C:\Users\you\AppData\Local\Programs\DoubleTake\doubletake.exe`}
	}
	accessDenied := errors.New(`copy doubletake.exe: open C:\Users\you\AppData\Local\Programs\DoubleTake\doubletake.exe: Access is denied.`)
	return []previewStep{
		{"Install: it failed, so this copy runs portable", installFailedDialog(accessDenied)},
		{"Install: an older version is installed (upgrade, installing has the focus)", installedVersionDialog(conflict("1.2.2"))},
		{"Install: a newer version is installed (downgrade warning)", installedVersionDialog(conflict("1.4.0"))},
		{"Install: the installed version is a dev build", installedVersionDialog(conflict("dev"))},
		{"Install: the installed version is unknown", installedVersionDialog(conflict(""))},
		{"Install: the installed copy is still open (after choosing to install)", installedStillOpenDialog()},
		{"Uninstall: the Cloudflare DNS state could not be read", dnsStatusUnknownDialog(errors.New("Get-NetAdapter: The service cannot be started."))},
		{"Uninstall: the question, Cloudflare DNS off", uninstallQuestionDialog(false)},
		{"Uninstall: the question, Cloudflare DNS still on", uninstallQuestionDialog(true)},
		{"Uninstall: turning DNS back failed, permission declined", dnsRestoreFailedDialog(netdns.ErrDeclined)},
		{"Uninstall: turning DNS back failed, other error", dnsRestoreFailedDialog(errors.New("Set-DnsClientServerAddress: Access is denied."))},
		{"Uninstall: some files could not be deleted", uninstallIncompleteDialog(errors.New(`remove C:\Users\you\AppData\Local\Programs\DoubleTake\ffmpeg.exe: The process cannot access the file because it is being used by another process.`))},
		{"Uninstall: done", uninstalledDialog()},
		{"Update: the install folder could not be found", updateFailedDialog(errors.New("LOCALAPPDATA is not set"))},
		{"Update: the new files could not be put in place", updateNotAppliedDialog("1.4.0", accessDenied)},
		{"Update: the new version did not start and could not be rolled back", rollbackFailedDialog("1.4.0", errors.New("its window did not open within 90s"), errors.New("rename doubletake.exe.old: Access is denied."))},
		{"Update: DoubleTake could not be started again", restartFailedDialog(errors.New("fork/exec doubletake.exe: The system cannot find the file specified."))},
	}
}

func TestSameVersionSkipsTheDialog(t *testing.T) {
	for _, c := range []struct {
		this, installed string
		want            bool
	}{
		{"1.3.0", "1.3.0", true},
		{"v1.3.0", "1.3.0", true},
		{"1.3.0", "1.2.2", false},
		{"1.3.0", "1.4.0", false},
		{"dev", "dev", false},
		{"1.3.0", "", false},
	} {
		got := sameVersion(install.Conflict{ThisVersion: c.this, InstalledVersion: c.installed})
		if got != c.want {
			t.Errorf("sameVersion(%q, installed %q) = %v, want %v", c.this, c.installed, got, c.want)
		}
	}
}
