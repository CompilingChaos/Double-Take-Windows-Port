//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"doubletake/internal/install"
	"doubletake/internal/netdns"
	"doubletake/internal/update"
	"golang.org/x/sys/windows"
)

// MessageBox results.
const (
	idRetry = 4
	idYes   = 6
	idNo    = 7
)

// handleInstall runs before the window opens. It returns true when this
// process has finished: it started the installed copy, the user chose to
// quit, or it uninstalled.
func handleInstall() bool {
	args := os.Args[1:]
	for _, arg := range args {
		if strings.EqualFold(arg, install.UninstallFlag) {
			runUninstall()
			return true
		}
	}
	launched, err := install.Ensure(version, args, update.InProgress(args), askAboutInstalledVersion)
	if err != nil {
		showMessage(windows.MB_OK|windows.MB_ICONWARNING, tr(
			"DoubleTake could not be installed:\n\n"+err.Error()+"\n\nIt will run from its current folder this time.",
			"DoubleTake konnte nicht installiert werden:\n\n"+err.Error()+"\n\nEs läuft dieses Mal aus seinem aktuellen Ordner."))
		return false
	}
	return launched
}

// askAboutInstalledVersion runs when a different doubletake.exe is already
// installed: the user either replaces it or runs this copy portable.
func askAboutInstalledVersion(c install.Conflict) install.Choice {
	installed := c.InstalledVersion
	if installed == "" {
		installed = tr("unknown", "unbekannt")
	}
	relation, older, newer := "", false, false
	switch order, ok := update.Compare(c.ThisVersion, c.InstalledVersion); {
	case !ok:
		relation = tr("a different build", "ein anderer Build")
	case order > 0:
		relation, newer = tr("newer", "neuer"), true
	case order < 0:
		relation, older = tr("older", "älter"), true
	default:
		relation = tr("the same version number, but a different build", "dieselbe Versionsnummer, aber ein anderer Build")
	}
	message := tr(
		"A different version of DoubleTake is already installed on this computer.\n\n"+
			"Installed: "+installed+"\nThis copy: "+c.ThisVersion+" ("+relation+")\n\n",
		"Auf diesem Computer ist bereits eine andere Version von DoubleTake installiert.\n\n"+
			"Installiert: "+installed+"\nDiese Kopie: "+c.ThisVersion+" ("+relation+")\n\n")
	if older {
		message += tr(
			"Installing this copy would go back to an older version.\n\n",
			"Wenn du diese Kopie installierst, gehst du auf eine ältere Version zurück.\n\n")
	}
	message += tr(
		"Yes: install this copy permanently. It replaces the installed version, and the Start menu and desktop shortcuts open it from now on.\n\n"+
			"No: run this copy once without installing (portable). The installed version stays as it is.\n\n"+
			"Cancel: close without doing either.",
		"Ja: Diese Kopie dauerhaft installieren. Sie ersetzt die installierte Version, und die Verknüpfungen im Startmenü und auf dem Desktop öffnen ab jetzt sie.\n\n"+
			"Nein: Diese Kopie einmal ohne Installation ausführen (portabel). Die installierte Version bleibt unverändert.\n\n"+
			"Abbrechen: Schließen, ohne etwas davon zu tun.")
	style := uint32(windows.MB_YESNOCANCEL | windows.MB_ICONQUESTION)
	if !newer {
		// Only an upgrade is the default; anything else needs a deliberate
		// choice.
		style |= windows.MB_DEFBUTTON2
	}
	switch showMessage(style, message) {
	case idYes:
	case idNo:
		return install.ChoicePortable
	default:
		return install.ChoiceQuit
	}
	// The installed copy cannot be replaced cleanly while it is open: it
	// would keep running next to the new one.
	for install.IsRunning(c.Target) {
		if showMessage(windows.MB_RETRYCANCEL|windows.MB_ICONWARNING, tr(
			"The installed DoubleTake is still open. Close its window, then choose Retry.",
			"Das installierte DoubleTake ist noch geöffnet. Schließe sein Fenster und wähle dann Wiederholen.")) != idRetry {
			return install.ChoiceQuit
		}
	}
	return install.ChoiceInstall
}

func runUninstall() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	state, statusErr := netdns.Status(ctx)
	dnsChanged := state.Changed()
	if statusErr != nil && !errors.Is(statusErr, netdns.ErrNoAdapter) && !errors.Is(statusErr, netdns.ErrUnsupported) {
		// Without the state DoubleTake cannot tell whether it has DNS
		// settings to restore, so the user decides.
		if showMessage(windows.MB_YESNO|windows.MB_ICONWARNING|windows.MB_DEFBUTTON2, tr(
			"DoubleTake could not check whether its Cloudflare DNS setting is on:\n\n"+statusErr.Error()+
				"\n\nIf it is on, removing DoubleTake now leaves your network adapters on Cloudflare DNS, and you would have to change them back in Windows Settings yourself.\n\nRemove DoubleTake anyway?",
			"DoubleTake konnte nicht prüfen, ob seine Cloudflare-DNS-Einstellung aktiv ist:\n\n"+statusErr.Error()+
				"\n\nFalls sie aktiv ist, bleiben deine Netzwerkadapter nach dem Entfernen auf Cloudflare-DNS, und du müsstest sie in den Windows-Einstellungen selbst zurückstellen.\n\nDoubleTake trotzdem entfernen?")) != idYes {
			return
		}
	}
	question := tr(
		"Remove DoubleTake from this computer?\n\nYour saved receiver pairings are kept.",
		"DoubleTake von diesem Computer entfernen?\n\nDeine gespeicherten Kopplungen bleiben erhalten.")
	if dnsChanged {
		question += tr(
			"\n\nCloudflare DNS is still on. DoubleTake will restore your previous DNS servers first; Windows will ask for administrator permission. This DNS feature is experimental and not guaranteed to be secure.",
			"\n\nCloudflare-DNS ist noch aktiv. DoubleTake stellt zuerst deine vorherigen DNS-Server wieder her; Windows fragt nach Administratorrechten. Diese DNS-Funktion ist experimentell und nicht garantiert sicher.")
	}
	if showMessage(windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_DEFBUTTON2, question) != idYes {
		return
	}
	if dnsChanged {
		if err := netdns.Disable(ctx); err != nil {
			// By default keep the app, so the user can still switch DNS back.
			if showMessage(windows.MB_YESNO|windows.MB_ICONERROR|windows.MB_DEFBUTTON2, tr(
				"Cloudflare DNS could not be turned off:\n\n"+dnsErrorMessage(err)+
					"\n\nIf you remove DoubleTake now, your network adapters stay on Cloudflare DNS until you change them back in Windows Settings. Choose No to keep DoubleTake and try again later.\n\nRemove DoubleTake anyway?",
				"Cloudflare-DNS konnte nicht ausgeschaltet werden:\n\n"+dnsErrorMessage(err)+
					"\n\nWenn du DoubleTake jetzt entfernst, bleiben deine Netzwerkadapter auf Cloudflare-DNS, bis du sie in den Windows-Einstellungen zurückstellst. Wähle Nein, um DoubleTake zu behalten und es später erneut zu versuchen.\n\nDoubleTake trotzdem entfernen?")) != idYes {
				return
			}
		}
	}
	if err := install.Uninstall(); err != nil {
		showMessage(windows.MB_OK|windows.MB_ICONWARNING, tr(
			"DoubleTake was removed, but some files could not be deleted:\n\n"+err.Error(),
			"DoubleTake wurde entfernt, aber einige Dateien konnten nicht gelöscht werden:\n\n"+err.Error()))
		return
	}
	showMessage(windows.MB_OK|windows.MB_ICONINFORMATION, tr("DoubleTake was removed.", "DoubleTake wurde entfernt."))
}

func tr(en, de string) string {
	if uiLocale() == "de" {
		return de
	}
	return en
}

func showMessage(style uint32, message string) int32 {
	text, _ := windows.UTF16PtrFromString(message)
	title, _ := windows.UTF16PtrFromString("DoubleTake")
	result, _ := windows.MessageBox(0, text, title, style|windows.MB_SETFOREGROUND)
	return result
}
