//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"doubletake/internal/daemon"
	"doubletake/internal/install"
	"doubletake/internal/update"
	"golang.org/x/sys/windows"
)

const (
	// updateFirstCheck lets the window settle before the first request.
	updateFirstCheck    = 10 * time.Second
	updateCheckInterval = 6 * time.Hour
	// updateHealthTimeout is how long the new version has to open its
	// window before the update is rolled back.
	updateHealthTimeout = 90 * time.Second
	cliName             = "doubletake-cli.exe"
)

// startUpdateChecks looks for a newer release now and then. A copy that is
// installed can update itself; a portable copy only points to the release.
func (b *backend) startUpdateChecks(ctx context.Context) {
	if failed := update.FailedArg(os.Args[1:]); failed != "" {
		b.setError(errors.New(tr(
			fmt.Sprintf("The update to DoubleTake %s did not start, so DoubleTake went back to version %s. That update will not be offered again.", failed, version),
			fmt.Sprintf("Das Update auf DoubleTake %s ist nicht gestartet, deshalb wurde Version %s wiederhergestellt. Dieses Update wird nicht erneut angeboten.", failed, version))))
	}
	if !update.Enabled(version) {
		return
	}
	installed := install.IsInstalledCopy()
	go func() {
		timer := time.NewTimer(updateFirstCheck)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			b.checkForUpdate(ctx, installed)
			timer.Reset(updateCheckInterval)
		}
	}()
}

// checkForUpdate asks GitHub for the latest release. Failing quietly is
// right here: being offline is normal, and the next check retries.
func (b *backend) checkForUpdate(ctx context.Context, installed bool) {
	release, err := (&update.Client{}).Latest(ctx)
	if err != nil {
		return
	}
	latest := release.Version()
	if !update.Newer(latest, version) || latest == update.Failed() {
		return
	}
	b.mu.Lock()
	b.release = release
	b.update = updateInfo{Version: latest, CanInstall: installed}
	b.mu.Unlock()
}

// installUpdate downloads and checks the new release while the app keeps
// running, then closes the window. main installs it once everything has
// shut down, and starts the new version.
func (b *backend) installUpdate() daemon.Response {
	b.mu.RLock()
	release, info, closeWindow := b.release, b.update, b.closeWindow
	b.mu.RUnlock()
	if release == nil {
		return daemon.Response{Error: tr("No update is available.", "Es ist kein Update verfügbar.")}
	}
	if !info.CanInstall {
		if err := openReleasePage(release.Page); err != nil {
			return daemon.Response{Error: tr("Could not open the download page: ", "Die Downloadseite konnte nicht geöffnet werden: ") + err.Error()}
		}
		return daemon.Response{OK: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	staged, err := downloadUpdate(ctx, release)
	if err != nil {
		return daemon.Response{Error: tr("The update could not be downloaded, nothing was changed: ", "Das Update konnte nicht heruntergeladen werden, es wurde nichts geändert: ") + err.Error()}
	}
	b.mu.Lock()
	b.staged = staged
	b.mu.Unlock()
	if closeWindow != nil {
		closeWindow()
	}
	return daemon.Response{OK: true}
}

// downloadUpdate fetches doubletake.exe, and doubletake-cli.exe when it is
// installed too, into the update folder and checks both.
func downloadUpdate(ctx context.Context, release *update.Release) (*stagedUpdate, error) {
	layout, err := install.DefaultLayout()
	if err != nil {
		return nil, err
	}
	dir, err := install.UpdateDir()
	if err != nil {
		return nil, err
	}
	client := &update.Client{}
	files := map[string]string{}
	for _, name := range []string{"doubletake.exe", cliName} {
		asset, ok := release.Asset(name)
		if name == cliName {
			if _, err := os.Stat(filepath.Join(layout.Dir, cliName)); err != nil || !ok {
				continue
			}
		} else if !ok {
			return nil, fmt.Errorf("release %s has no %s", release.Tag, name)
		}
		path, err := client.Download(ctx, asset, dir)
		if err != nil {
			return nil, err
		}
		want := ""
		if name == "doubletake.exe" {
			want = release.Version()
		}
		if err := update.VerifyExecutable(ctx, path, want); err != nil {
			return nil, err
		}
		files[name] = path
	}
	return &stagedUpdate{version: release.Version(), files: files}, nil
}

// finishUpdate runs after the window closed and the daemon stopped. It
// moves the new files into place, starts the new version and waits until
// its window is up. If it does not come up, the previous files go back and
// the previous version starts again.
func finishUpdate(s *stagedUpdate) {
	layout, err := install.DefaultLayout()
	if err != nil {
		updateFailedDialog(err).show()
		return
	}
	target := layout.Target()
	applied, err := install.ApplyUpdate(s.files, s.version, version)
	if err != nil {
		updateNotAppliedDialog(s.version, err).show()
		startDetached(target)
		return
	}
	check, err := update.NewHealthCheck()
	if err != nil {
		rollBackUpdate(applied, target, s.version, err)
		return
	}
	defer check.Close()
	cmd := exec.Command(target, check.Arg())
	cmd.Dir = filepath.Dir(target)
	if err := cmd.Start(); err != nil {
		rollBackUpdate(applied, target, s.version, err)
		return
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	if err := check.Wait(exited, updateHealthTimeout); err != nil {
		_ = cmd.Process.Kill()
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
		}
		rollBackUpdate(applied, target, s.version, err)
		return
	}
	// The new version is up and keeps running after this process exits.
	// The files it replaced are deleted the next time DoubleTake starts.
}

func rollBackUpdate(applied *install.Applied, target, failedVersion string, cause error) {
	_ = update.RecordFailed(failedVersion)
	if err := applied.Rollback(); err != nil {
		if rollbackFailedDialog(failedVersion, cause, err).show() == answerOpenPage {
			_ = openReleasePage(update.PageURLPrefix + "latest")
		}
		return
	}
	startDetached(target, update.FailedFlag+failedVersion)
}

func startDetached(target string, args ...string) {
	cmd := exec.Command(target, args...)
	cmd.Dir = filepath.Dir(target)
	if err := cmd.Start(); err != nil {
		restartFailedDialog(err).show()
		return
	}
	_ = cmd.Process.Release()
}

func updateFailedDialog(err error) dialog {
	return dialog{
		stage: stageUpdate(), tone: toneDanger,
		title: tr("The update couldn't be installed", "Das Update konnte nicht installiert werden"),
		body: []string{fmt.Sprintf(tr(
			"Nothing was changed. Open DoubleTake again to keep using version %s.",
			"Es wurde nichts geändert. Öffne DoubleTake erneut, um Version %s weiter zu verwenden."), version)},
		details: err.Error(),
		buttons: []dialogButton{{tr("Close", "Schließen"), answerOK, buttonPrimary}},
		focus:   answerOK,
	}
}

func updateNotAppliedDialog(newVersion string, err error) dialog {
	return dialog{
		stage: stageUpdate(), tone: toneWarning,
		title: fmt.Sprintf(tr("DoubleTake %s couldn't be installed", "DoubleTake %s konnte nicht installiert werden"), newVersion),
		body: []string{fmt.Sprintf(tr(
			"DoubleTake stays on version %s and opens again.",
			"DoubleTake bleibt auf Version %s und öffnet sich wieder."), version)},
		details: err.Error(),
		buttons: []dialogButton{{fmt.Sprintf(tr("Open DoubleTake %s", "DoubleTake %s öffnen"), version), answerOK, buttonPrimary}},
		focus:   answerOK,
	}
}

func rollbackFailedDialog(failedVersion string, cause, err error) dialog {
	return dialog{
		stage: stageUpdate(), tone: toneDanger,
		title: fmt.Sprintf(tr("DoubleTake %s didn't start", "DoubleTake %s ist nicht gestartet"), failedVersion),
		body: []string{tr(
			"The previous version couldn't be restored either.",
			"Die vorherige Version konnte auch nicht wiederhergestellt werden.")},
		note: tr(
			"Please download DoubleTake again from its GitHub release page.",
			"Bitte lade DoubleTake erneut von seiner GitHub-Releaseseite herunter."),
		details: "Start: " + cause.Error() + "\n" + tr("Restore: ", "Wiederherstellen: ") + err.Error(),
		buttons: []dialogButton{
			{tr("Close", "Schließen"), answerDismiss, buttonSecondary},
			{tr("Open download page", "Downloadseite öffnen"), answerOpenPage, buttonPrimary},
		},
		focus: answerOpenPage,
	}
}

func restartFailedDialog(err error) dialog {
	return dialog{
		stage: stageUpdate(), tone: toneDanger,
		title: tr("DoubleTake couldn't restart", "DoubleTake konnte nicht neu starten"),
		body: []string{tr(
			"Open it again from the Start menu.",
			"Öffne es erneut über das Startmenü.")},
		details: err.Error(),
		buttons: []dialogButton{{tr("Close", "Schließen"), answerOK, buttonPrimary}},
		focus:   answerOK,
	}
}

// openReleasePage opens a release page of DoubleTake's own repository in
// the browser. Any other address is refused.
func openReleasePage(page string) error {
	if !strings.HasPrefix(page, update.PageURLPrefix) || strings.ContainsAny(page, " \"<>") {
		return fmt.Errorf("unexpected address %q", page)
	}
	verb, _ := windows.UTF16PtrFromString("open")
	target, err := windows.UTF16PtrFromString(page)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL)
}

// firstFrameShown runs once the window has drawn. An updated version
// started by finishUpdate reports here that it works.
func firstFrameShown() { update.SignalHealthy(os.Args[1:]) }
