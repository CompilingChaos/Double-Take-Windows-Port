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
		installFailedDialog(err).show()
		return false
	}
	return launched
}

func installFailedDialog(err error) dialog {
	return dialog{
		stage: stageSetup(), tone: toneWarning,
		title: tr("DoubleTake couldn't be installed", "DoubleTake konnte nicht installiert werden"),
		body: []string{tr(
			"It runs from its current folder this time instead.",
			"Es läuft dieses Mal stattdessen aus seinem aktuellen Ordner.")},
		details: err.Error(),
		buttons: []dialogButton{{tr("Continue", "Weiter"), answerOK, buttonPrimary}},
		focus:   answerOK,
	}
}

// askAboutInstalledVersion runs when a different doubletake.exe is already
// installed: the user either replaces it or runs this copy portable.
func askAboutInstalledVersion(c install.Conflict) install.Choice {
	if sameVersion(c) {
		// Installing would change nothing worth asking about, so this copy
		// runs where it is. (An identical file never gets here: the
		// installed copy is started instead.)
		return install.ChoicePortable
	}
	switch installedVersionDialog(c).show() {
	case answerInstall:
	case answerPortable:
		return install.ChoicePortable
	default:
		return install.ChoiceQuit
	}
	// The installed copy cannot be replaced cleanly while it is open: it
	// would keep running next to the new one.
	for install.IsRunning(c.Target) {
		if installedStillOpenDialog().show() != answerRetry {
			return install.ChoiceQuit
		}
	}
	return install.ChoiceInstall
}

// sameVersion reports whether the installed DoubleTake has this copy's
// version number. A build without a release number, such as "dev", never
// matches: it may be any build.
func sameVersion(c install.Conflict) bool {
	order, ok := update.Compare(c.ThisVersion, c.InstalledVersion)
	return ok && order == 0
}

func installedVersionDialog(c install.Conflict) dialog {
	installed := c.InstalledVersion
	if installed == "" {
		installed = tr("unknown", "unbekannt")
	}
	d := dialog{
		stage: stageSetup(), tone: toneInfo, icon: "download",
		title: tr("DoubleTake is already installed", "DoubleTake ist bereits installiert"),
		body: []string{tr(
			"A different version of DoubleTake is installed on this computer. Choose what to do with this copy.",
			"Auf diesem Computer ist eine andere Version von DoubleTake installiert. Wähle, was mit dieser Kopie passieren soll.")},
	}
	relation := ""
	replace := tr("Install this copy instead", "Stattdessen diese Kopie installieren")
	// Only an upgrade is the default; anything else needs a deliberate
	// choice, so running once keeps the focus.
	d.focus = answerPortable
	switch order, ok := update.Compare(c.ThisVersion, c.InstalledVersion); {
	case !ok:
		relation = tr("a different build", "ein anderer Build")
	case order > 0:
		relation = tr("newer", "neuer")
		d.title = tr("Update the installed DoubleTake?", "Das installierte DoubleTake aktualisieren?")
		d.body = []string{tr(
			"An older version of DoubleTake is installed on this computer.",
			"Auf diesem Computer ist eine ältere Version von DoubleTake installiert.")}
		replace = tr("Update to "+c.ThisVersion, "Auf "+c.ThisVersion+" aktualisieren")
		d.focus = answerInstall
	case order < 0:
		relation = tr("older", "älter")
		d.tone, d.icon = toneWarning, ""
		d.title = tr("A newer DoubleTake is installed", "Ein neueres DoubleTake ist installiert")
		d.body = []string{tr(
			"This copy is older than the version installed on this computer.",
			"Diese Kopie ist älter als die Version, die auf diesem Computer installiert ist.")}
		d.note = tr(
			"Installing it goes back to an older version.",
			"Wenn du sie installierst, gehst du auf eine ältere Version zurück.")
		replace = tr("Go back to "+c.ThisVersion, "Zurück zu "+c.ThisVersion)
	default:
		// sameVersion skips the dialog for this.
		relation = tr("same version", "gleiche Version")
	}
	d.facts = [][2]string{
		{tr("Installed", "Installiert"), installed},
		{tr("This copy", "Diese Kopie"), c.ThisVersion + "  ·  " + relation},
	}
	d.options = []dialogOption{
		{replace, tr(
			"Replaces the installed version. The Start menu and desktop shortcuts open it from now on.",
			"Ersetzt die installierte Version. Die Verknüpfungen im Startmenü und auf dem Desktop öffnen ab jetzt sie."), answerInstall},
		{tr("Run once without installing", "Einmal ohne Installation ausführen"), tr(
			"Portable: the installed version stays as it is.",
			"Portabel: Die installierte Version bleibt unverändert."), answerPortable},
	}
	d.buttons = []dialogButton{{tr("Close", "Schließen"), answerDismiss, buttonSecondary}}
	return d
}

func installedStillOpenDialog() dialog {
	return dialog{
		stage: stageSetup(), tone: toneWarning,
		title: tr("Close the installed DoubleTake first", "Schließe zuerst das installierte DoubleTake"),
		body: []string{tr(
			"It is still open, so it can't be replaced yet. Close its window, then choose Try again.",
			"Es ist noch geöffnet und kann deshalb noch nicht ersetzt werden. Schließe sein Fenster und wähle dann Erneut versuchen.")},
		buttons: []dialogButton{
			{tr("Cancel", "Abbrechen"), answerDismiss, buttonSecondary},
			{tr("Try again", "Erneut versuchen"), answerRetry, buttonPrimary},
		},
		focus: answerRetry,
	}
}

func runUninstall() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	state, statusErr := netdns.Status(ctx)
	dnsChanged := state.Changed()
	if statusErr != nil && !errors.Is(statusErr, netdns.ErrNoAdapter) && !errors.Is(statusErr, netdns.ErrUnsupported) {
		// Without the state DoubleTake cannot tell whether it has DNS
		// settings to restore, so the user decides.
		if dnsStatusUnknownDialog(statusErr).show() != answerRemove {
			return
		}
	}
	if uninstallQuestionDialog(dnsChanged).show() != answerRemove {
		return
	}
	if dnsChanged {
		if err := netdns.Disable(ctx); err != nil {
			// By default keep the app, so the user can still switch DNS back.
			if dnsRestoreFailedDialog(err).show() != answerRemove {
				return
			}
		}
	}
	if err := install.Uninstall(); err != nil {
		uninstallIncompleteDialog(err).show()
		return
	}
	uninstalledDialog().show()
}

// keepOrRemove are the buttons of a question about removing DoubleTake.
// Keeping it has the focus.
func keepOrRemove(remove string) []dialogButton {
	return []dialogButton{
		{tr("Keep DoubleTake", "DoubleTake behalten"), answerDismiss, buttonSecondary},
		{remove, answerRemove, buttonDanger},
	}
}

func dnsStatusUnknownDialog(err error) dialog {
	return dialog{
		stage: stageUninstall(), tone: toneWarning,
		title: tr("Couldn't check your DNS setting", "DNS-Einstellung konnte nicht geprüft werden"),
		body: []string{tr(
			"DoubleTake can't tell whether its Cloudflare DNS setting is on.",
			"DoubleTake kann nicht erkennen, ob seine Cloudflare-DNS-Einstellung aktiv ist.")},
		note: tr(
			"If it is on, removing DoubleTake now leaves your network adapters on Cloudflare DNS, and you would have to change them back in Windows Settings yourself.",
			"Falls sie aktiv ist, bleiben deine Netzwerkadapter nach dem Entfernen auf Cloudflare-DNS, und du müsstest sie in den Windows-Einstellungen selbst zurückstellen."),
		details: err.Error(),
		buttons: keepOrRemove(tr("Remove anyway", "Trotzdem entfernen")),
		focus:   answerDismiss,
	}
}

func uninstallQuestionDialog(dnsChanged bool) dialog {
	d := dialog{
		stage: stageUninstall(), tone: toneDanger, icon: "trash",
		title: tr("Remove DoubleTake from this computer?", "DoubleTake von diesem Computer entfernen?"),
		body: []string{tr(
			"The app, its Start menu and desktop shortcuts are removed. Your saved receiver pairings are kept.",
			"Die App und ihre Verknüpfungen im Startmenü und auf dem Desktop werden entfernt. Deine gespeicherten Kopplungen bleiben erhalten.")},
		buttons: keepOrRemove(tr("Remove DoubleTake", "DoubleTake entfernen")),
		focus:   answerDismiss,
	}
	if dnsChanged {
		d.body = append(d.body, tr(
			"Cloudflare DNS is still on. DoubleTake restores your previous DNS servers first; Windows will ask for administrator permission.",
			"Cloudflare-DNS ist noch aktiv. DoubleTake stellt zuerst deine vorherigen DNS-Server wieder her; Windows fragt nach Administratorrechten."))
		d.note = tr(
			"This DNS feature is experimental and not guaranteed to be secure.",
			"Diese DNS-Funktion ist experimentell und nicht garantiert sicher.")
	}
	return d
}

func dnsRestoreFailedDialog(err error) dialog {
	return dialog{
		stage: stageUninstall(), tone: toneDanger,
		title: tr("Cloudflare DNS couldn't be turned off", "Cloudflare-DNS konnte nicht ausgeschaltet werden"),
		body: []string{dnsErrorMessage(err), tr(
			"Keep DoubleTake to try again later.",
			"Behalte DoubleTake, um es später erneut zu versuchen.")},
		note: tr(
			"If you remove DoubleTake now, your network adapters stay on Cloudflare DNS until you change them back in Windows Settings.",
			"Wenn du DoubleTake jetzt entfernst, bleiben deine Netzwerkadapter auf Cloudflare-DNS, bis du sie in den Windows-Einstellungen zurückstellst."),
		buttons: keepOrRemove(tr("Remove anyway", "Trotzdem entfernen")),
		focus:   answerDismiss,
	}
}

func uninstallIncompleteDialog(err error) dialog {
	return dialog{
		stage: stageUninstall(), tone: toneWarning,
		title: tr("Some files were left behind", "Einige Dateien sind zurückgeblieben"),
		body: []string{tr(
			"DoubleTake was removed, but some of its files couldn't be deleted.",
			"DoubleTake wurde entfernt, aber einige seiner Dateien konnten nicht gelöscht werden.")},
		details: err.Error(),
		buttons: []dialogButton{{tr("Done", "Fertig"), answerOK, buttonPrimary}},
		focus:   answerOK,
	}
}

func uninstalledDialog() dialog {
	return dialog{
		stage: stageUninstall(), tone: toneSuccess, icon: "check",
		title: tr("DoubleTake was removed", "DoubleTake wurde entfernt"),
		body: []string{tr(
			"It is no longer installed on this computer.",
			"Es ist nicht mehr auf diesem Computer installiert.")},
		buttons: []dialogButton{{tr("Done", "Fertig"), answerOK, buttonPrimary}},
		focus:   answerOK,
	}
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
