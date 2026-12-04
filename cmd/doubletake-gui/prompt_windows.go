//go:build windows

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"time"
	"unsafe"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"golang.org/x/sys/windows"
)

// answer is what the user chose in a dialog.
type answer int

const (
	// answerDismiss is Cancel, Close, Escape and the window's close button.
	answerDismiss answer = iota
	answerOK
	answerInstall
	answerPortable
	answerRetry
	answerRemove
	answerOpenPage
)

func (a answer) String() string {
	return [...]string{"dismiss", "ok", "install", "portable", "retry", "remove", "open page"}[a]
}

// tone is a dialog's accent: its icon tile and main button.
type tone int

const (
	toneInfo tone = iota
	toneSuccess
	toneWarning
	toneDanger
)

func (t tone) accent() color.NRGBA {
	return [...]color.NRGBA{blue, green, rgb(0xf5b54a), rgb(0xff6b85)}[t]
}

// buttonKind is how a footer button looks.
type buttonKind int

const (
	buttonSecondary buttonKind = iota
	buttonPrimary
	buttonDanger
)

type dialogButton struct {
	label  string
	answer answer
	kind   buttonKind
}

// dialogOption is a large choice card, for a question with more than a
// yes or a no to it.
type dialogOption struct {
	title, detail string
	answer        answer
}

// dialog is one of DoubleTake's own message windows, drawn like the rest
// of the app instead of as a Windows message box.
type dialog struct {
	// stage names what DoubleTake is doing, in the header: setting up,
	// uninstalling or updating.
	stage string
	tone  tone
	// icon is a glyph name; empty shows an exclamation mark.
	icon  string
	title string
	body  []string
	// note is a paragraph in the accent colour, for what matters most.
	note string
	// facts are label and value rows, such as two version numbers.
	facts [][2]string
	// details is technical text, shown in a monospace well.
	details string
	options []dialogOption
	buttons []dialogButton
	// focus is the answer whose button or option has keyboard focus at
	// first, so Enter picks it. Escape and closing the window give
	// answerDismiss.
	focus answer
}

const (
	dialogWidth   = 540
	dialogPad     = 32
	dialogHeader  = 72
	dialogFooter  = 80
	dialogButtonH = 42
)

func stageSetup() string     { return tr("Setup", "Einrichtung") }
func stageUninstall() string { return tr("Uninstall", "Deinstallation") }
func stageUpdate() string    { return tr("Update", "Update") }

// show opens the dialog in its own window and waits for an answer.
func (d dialog) show() answer {
	ui := newDialogUI(d)
	height := ui.measure()
	w := new(app.Window)
	w.Option(app.Title("DoubleTake"), app.Size(unit.Dp(dialogWidth), unit.Dp(height)))
	w.Perform(system.ActionRaise)
	result := answerDismiss
	chosen := false
	var hwnd uintptr
	var ops op.Ops
	for {
		switch e := w.Event().(type) {
		case app.ViewEvent:
			configureView(e)
			if v, ok := e.(app.Win32ViewEvent); ok && v.Valid() && hwnd == 0 {
				hwnd = v.HWND
				// Off the event loop: resizing sends the window messages
				// that its thread only handles once this event returns.
				go fitWindow(hwnd, dialogWidth, height)
			}
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			a, ok, needed := ui.layout(gtx)
			if ok && !chosen {
				result, chosen = a, true
				// Close after this frame; the window has nothing more to say.
				go w.Perform(system.ActionClose)
			}
			if needed > height && hwnd != 0 {
				// The text came out taller on screen than measured.
				height = needed
				go fitWindow(hwnd, dialogWidth, height)
			}
			e.Frame(gtx.Ops)
		case app.DestroyEvent:
			return result
		}
	}
}

var (
	procGetDpiForWindow          = user32.NewProc("GetDpiForWindow")
	procGetWindowLongPtr         = user32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtr         = user32.NewProc("SetWindowLongPtrW")
	procAdjustWindowRectExForDpi = user32.NewProc("AdjustWindowRectExForDpi")
	procMonitorFromWindow        = user32.NewProc("MonitorFromWindow")
	procGetMonitorInfo           = user32.NewProc("GetMonitorInfoW")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
)

type winRect struct{ left, top, right, bottom int32 }

type monitorInfo struct {
	size          uint32
	monitor, work winRect
	flags         uint32
}

// fitWindow makes the window a dialog of fixed size whose inside is
// widthDp by heightDp, centred on its screen. Gio's own minimum and
// maximum size leave the title bar out, which cut the bottom off.
func fitWindow(hwnd uintptr, widthDp, heightDp int) {
	const (
		gwlStyle        = ^uintptr(15) // GWL_STYLE, -16
		gwlExStyle      = ^uintptr(19) // GWL_EXSTYLE, -20
		wsThickFrame    = 0x00040000
		wsMaximizeBox   = 0x00010000
		monitorNearest  = 2
		swpNoZOrder     = 0x0004
		swpNoActivate   = 0x0010
		swpFrameChanged = 0x0020
		defaultDPI      = 96
	)
	dpi, _, _ := procGetDpiForWindow.Call(hwnd)
	if dpi == 0 {
		dpi = defaultDPI
	}
	px := func(v int) int32 { return int32((v*int(dpi) + defaultDPI/2) / defaultDPI) }
	style, _, _ := procGetWindowLongPtr.Call(hwnd, gwlStyle)
	style &^= wsThickFrame | wsMaximizeBox
	procSetWindowLongPtr.Call(hwnd, gwlStyle, style)
	exStyle, _, _ := procGetWindowLongPtr.Call(hwnd, gwlExStyle)
	r := winRect{right: px(widthDp), bottom: px(heightDp)}
	procAdjustWindowRectExForDpi.Call(uintptr(unsafe.Pointer(&r)), style, 0, exStyle, dpi)
	width, height := r.right-r.left, r.bottom-r.top
	var x, y int32
	info := monitorInfo{size: uint32(unsafe.Sizeof(monitorInfo{}))}
	monitor, _, _ := procMonitorFromWindow.Call(hwnd, monitorNearest)
	if ok, _, _ := procGetMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
		work := info.work
		x = work.left + (work.right-work.left-width)/2
		y = work.top + max(0, (work.bottom-work.top-height)/2)
	}
	procSetWindowPos.Call(hwnd, 0, uintptr(int(x)), uintptr(int(y)), uintptr(width), uintptr(height),
		swpNoZOrder|swpNoActivate|swpFrameChanged)
}

type dialogUI struct {
	d        dialog
	ui       *desktop
	options  []widget.Clickable
	buttons  []widget.Clickable
	focused  bool
	bg       paint.ImageOp
	bgSize   image.Point
	stageCap string
}

func newDialogUI(d dialog) *dialogUI {
	ui := &desktop{theme: desktopTheme(), german: uiLocale() == "de"}
	if logo, err := png.Decode(bytes.NewReader(appIcon)); err == nil {
		ui.icon = paint.NewImageOp(logo)
	}
	return &dialogUI{
		d: d, ui: ui,
		options:  make([]widget.Clickable, len(d.options)),
		buttons:  make([]widget.Clickable, len(d.buttons)),
		stageCap: spaced(strings.ToUpper(d.stage)),
	}
}

// measure lays the dialog out once, off screen, at this computer's display
// scale, and returns the window height it needs in dp.
func (u *dialogUI) measure() int {
	scale := float32(96)
	if dpi, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("GetDpiForSystem").Call(); dpi != 0 {
		scale = float32(dpi)
	}
	metric := unit.Metric{PxPerDp: scale / 96, PxPerSp: scale / 96}
	gtx := layout.Context{
		Ops:         new(op.Ops),
		Metric:      metric,
		Constraints: layout.Exact(image.Pt(metric.Dp(dialogWidth), metric.Dp(2000))),
		Now:         time.Now(),
	}
	return u.draw(gtx, false)
}

// layout draws a frame and reports the answer once the user has chosen,
// and the window height in dp the dialog needs.
func (u *dialogUI) layout(gtx layout.Context) (answer, bool, int) {
	if !u.focused {
		u.focused = true
		if tag := u.focusTag(); tag != nil {
			gtx.Execute(key.FocusCmd{Tag: tag})
		}
	}
	chosen, ok := u.events(gtx)
	needed := u.draw(gtx, true)
	return chosen, ok, needed
}

func (u *dialogUI) events(gtx layout.Context) (answer, bool) {
	for {
		e, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		if k, ok := e.(key.Event); ok && k.State == key.Press {
			return answerDismiss, true
		}
	}
	for i := range u.options {
		if u.options[i].Clicked(gtx) {
			return u.d.options[i].answer, true
		}
	}
	for i := range u.buttons {
		if u.buttons[i].Clicked(gtx) {
			return u.d.buttons[i].answer, true
		}
	}
	return 0, false
}

func (u *dialogUI) focusTag() *widget.Clickable {
	for i, o := range u.d.options {
		if o.answer == u.d.focus {
			return &u.options[i]
		}
	}
	for i, b := range u.d.buttons {
		if b.answer == u.d.focus {
			return &u.buttons[i]
		}
	}
	return nil
}

// draw lays out the whole window and returns the height it needs in dp.
// With paint false it only measures.
func (u *dialogUI) draw(gtx layout.Context, painted bool) int {
	d, ui := u.d, u.ui
	size := gtx.Constraints.Max
	w := int(float32(size.X)/gtx.Metric.PxPerDp + .5)
	h := int(float32(size.Y)/gtx.Metric.PxPerDp + .5)
	if painted {
		if u.bgSize != size {
			u.bg = paint.NewImageOp(backgroundImage(image.Pt(240, max(1, 240*size.Y/max(1, size.X)))))
			u.bgSize = size
		}
		drawImage(gtx, u.bg, image.Rectangle{Max: size})
		// The midnight-blue card of the app's own dialogs, over its glow.
		gradient(gtx, image.Rectangle{Max: size}, 0, rgba(0x13284a, 200), rgba(0x070e1a, 150), color.NRGBA{})
	} else {
		// Measuring: draw into a recording that is thrown away.
		defer op.Record(gtx.Ops).Stop()
	}

	// Header, as in the main window's top bar.
	box(gtx, rect(gtx, 0, 0, w, dialogHeader), 0, rgba(0x050a12, 184), color.NRGBA{})
	box(gtx, rect(gtx, 0, dialogHeader-1, w, 1), 0, line, color.NRGBA{})
	drawImage(gtx, ui.icon, rect(gtx, 24, 16, 40, 40))
	ui.label(gtx, rect(gtx, 76, 17, 260, 22), layout.W, 17, font.Bold, ink, "DoubleTake")
	ui.label(gtx, rect(gtx, 76, 39, 300, 16), layout.W, 10, font.Normal, muted, u.stageCap)

	accent := d.tone.accent()
	x, textW := dialogPad, w-2*dialogPad
	y := dialogHeader + 30
	box(gtx, rect(gtx, x, y, 46, 46), 14, withAlpha(accent, 36), withAlpha(accent, 70))
	if d.icon == "" {
		ui.label(gtx, rect(gtx, x, y, 46, 46), layout.Center, 22, font.Bold, accent, "!")
	} else {
		glyph(gtx, rect(gtx, x+11, y+11, 24, 24), d.icon, accent)
	}
	y += 46 + 20
	y += ui.paragraph(gtx, x, y, textW, 21, font.Bold, "", ink, d.title, 0)
	for _, p := range d.body {
		y += 10
		y += ui.paragraph(gtx, x, y, textW, 13, font.Normal, "", rgb(0xb9c8dc), p, 0)
	}
	if d.note != "" {
		y += 14
		y += ui.paragraph(gtx, x, y, textW, 13, font.SemiBold, "", tint(accent), d.note, 0)
	}
	if len(d.facts) > 0 {
		y += 18
		const row = 34
		box(gtx, rect(gtx, x, y, textW, row*len(d.facts)), 12, rgba(0x02060c, 120), line)
		for i, f := range d.facts {
			ry := y + row*i
			if i > 0 {
				box(gtx, rect(gtx, x+14, ry, textW-28, 1), 0, line, color.NRGBA{})
			}
			ui.label(gtx, rect(gtx, x+16, ry, 140, row), layout.W, 12, font.Normal, muted, f[0])
			ui.label(gtx, rect(gtx, x+150, ry, textW-166, row), layout.E, 13, font.SemiBold, ink, f[1])
		}
		y += row * len(d.facts)
	}
	if d.details != "" {
		y += 18
		inner := textW - 28
		height := ui.textHeight(gtx, inner, 11, font.Normal, monoTypeface, d.details, 6) + 24
		box(gtx, rect(gtx, x, y, textW, height), 12, rgba(0x02060c, 160), line)
		ui.paragraph(gtx, x+14, y+12, inner, 11, font.Normal, monoTypeface, rgb(0x9fb2cc), d.details, 6)
		y += height
	}
	if len(d.options) > 0 {
		y += 22
		for i, o := range d.options {
			if i > 0 {
				y += 10
			}
			y += u.option(gtx, x, y, textW, o, &u.options[i])
		}
	}
	y += 30

	// Footer with the buttons, right-aligned; the main one is last.
	footer := max(y, h-dialogFooter)
	box(gtx, rect(gtx, 0, footer, w, dialogFooter), 0, rgba(0x050a12, 200), color.NRGBA{})
	box(gtx, rect(gtx, 0, footer, w, 1), 0, line, color.NRGBA{})
	right := w - 24
	by := footer + (dialogFooter-dialogButtonH)/2
	for i := len(d.buttons) - 1; i >= 0; i-- {
		b := d.buttons[i]
		bw := max(112, ui.widthDp(gtx, 13, font.SemiBold, b.label)+44)
		right -= bw
		fill, end, border, fg := rgba(0xffffff, 9), color.NRGBA{}, line, ink
		switch b.kind {
		case buttonPrimary:
			fill, end, border = rgb(0x2f6fb8), rgb(0x4a8fd9), color.NRGBA{}
			if d.tone == toneWarning {
				fill, end = rgb(0xb7791f), rgb(0xd99a2b)
			}
		case buttonDanger:
			fill, end, border = rgb(0xb0334c), rgb(0xd44a64), color.NRGBA{}
		}
		ui.button(gtx, rect(gtx, right, by, bw, dialogButtonH), &u.buttons[i], 13, fill, end, border, fg, b.label, "", 13)
		right -= 10
	}
	semantic.LabelOp(d.title).Add(gtx.Ops)
	return y + dialogFooter
}

// option draws a choice card and returns its height in dp.
func (u *dialogUI) option(gtx layout.Context, x, y, width int, o dialogOption, click *widget.Clickable) int {
	ui := u.ui
	const pad = 16
	textW := width - 2*pad - 30
	titleH := ui.textHeight(gtx, textW, 14, font.SemiBold, "", o.title, 0)
	detailH := ui.textHeight(gtx, textW, 12, font.Normal, "", o.detail, 0)
	height := pad + titleH + 4 + detailH + pad
	at(gtx, dp(gtx, x), dp(gtx, y), func() {
		ctx := gtx
		ctx.Constraints = layout.Exact(image.Pt(dp(gtx, width), dp(gtx, height)))
		click.Layout(ctx, func(ctx layout.Context) layout.Dimensions {
			surface := rect(ctx, 0, 0, width, height)
			fill, border, arrow := rgba(0x0c192c, 190), line, dim
			if click.Hovered() {
				fill, border, arrow = rgba(0x16294a, 220), rgba(0x67b2ff, 90), blue
			}
			box(ctx, surface, 14, fill, border)
			if ctx.Focused(click) {
				box(ctx, rect(ctx, 1, 1, width-2, height-2), 13, color.NRGBA{}, blue)
				arrow = blue
			}
			ui.paragraph(ctx, pad, pad, textW, 14, font.SemiBold, "", ink, o.title, 0)
			ui.paragraph(ctx, pad, pad+titleH+4, textW, 12, font.Normal, "", muted, o.detail, 0)
			glyph(ctx, rect(ctx, width-pad-20, (height-20)/2, 20, 20), "chevron", arrow)
			pointer.CursorPointer.Add(ctx.Ops)
			semantic.LabelOp(o.title).Add(ctx.Ops)
			return layout.Dimensions{Size: ctx.Constraints.Max}
		})
	})
	return height
}

func withAlpha(c color.NRGBA, alpha uint8) color.NRGBA {
	c.A = alpha
	return c
}

// tint lightens an accent colour for text on the dark background.
func tint(c color.NRGBA) color.NRGBA {
	lift := func(v uint8) uint8 { return uint8(int(v) + (255-int(v))/3) }
	return color.NRGBA{R: lift(c.R), G: lift(c.G), B: lift(c.B), A: 255}
}

// spaced puts a space between letters, like the main window's tagline.
func spaced(s string) string {
	return strings.Join(strings.Split(s, ""), " ")
}
