//go:build windows && amd64

package win

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"typenext/internal/core"
	"typenext/internal/win/uia"
	"unsafe"
)

const (
	wmApp             = 0x8000
	wmDispatch        = wmApp + 1
	wmTray            = wmApp + 2
	idSave            = 100
	idTest            = 101
	idInspect         = 102
	idQuit            = 104
	idPad             = 105
	idPause           = 106
	idHotkeys         = 107
	idHotkeyApply     = 108
	idHotkeyDefaults  = 109
	idHotkeyClose     = 110
	idModelRemove     = 117
	idAddApp          = 118
	ctrlHotkeySuggest = 211
	ctrlHotkeyAccept  = 212
	ctrlHotkeyPause   = 213
	ctrlHotkeyStatus1 = 214
	ctrlHotkeyMessage = 217
	ctrlSavedModel    = 201
	ctrlPause         = 204
	ctrlPrefix        = 205
	ctrlSuffix        = 206
	ctrlAuto          = 207
	ctrlTab           = 208
	ctrlAllowed       = 210
)

type app struct {
	apiWindow         uintptr
	apiDraft          core.Config
	connectionLabel   uintptr
	lastRemoteRequest time.Time
	testRunning       bool

	window, overlay, pad, padEdit uintptr
	instance, icon, smallIcon     uintptr
	theme                         palette
	brushes                       map[uintptr]uintptr
	fonts                         map[fontKey]uintptr
	layouts                       map[uintptr]*windowLayout
	placements                    map[uintptr]placement
	cfg                           core.Config
	configPath                    string
	controls                      map[int]uintptr
	askingPending                 bool
	statusLabel                   uintptr
	shortcutLabel, hotkeyWindow   uintptr
	hotkeys                       *core.HotkeySet
	hotkeyStates                  []core.HotkeyStatus
	jobs                          chan func()
	worker                        *uia.Worker
	client                        *core.Client
	revision                      atomic.Uint64
	cancel                        context.CancelFunc
	snapshot                      *core.TextContext
	suggestion                    string
	candidateReady                bool
	tabAcceptHeld                 bool
	running                       bool
	enabled                       bool
	lastActivity                  time.Time
	autoArmed                     bool
	lastForeground                uintptr
	overlayState                  overlayState
	overlayModel, overlayText     string
	overlayHints                  []overlayHint
	overlayWidth                  int
	overlayFramed                 bool // Windows draws the rounded outline and shadow.
	inspectAt                     time.Time
	trayMessage                   uint32
	scale                         float64 // System scale; see scaleOf for each window.
}

var currentApp *app

func Run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// All HWNDs and input hooks live on this OS thread.
	// Accessibility uses a dedicated MTA thread, and inference runs outside both of those threads.
	// The embedded manifest sets DPI awareness before any window exists.
	path, e := core.ConfigPath()
	if e != nil {
		return e
	}
	cfg, configErr := core.LoadConfig(path)
	cfg.EnsureModelProfiles()
	worker, e := newAccessibilityWorker()
	if e != nil {
		return e
	}
	inst, _, _ := pGetModuleHandle.Call(0)
	a := &app{cfg: cfg, configPath: path, worker: worker, client: core.NewClient(), jobs: make(chan func(), 128), controls: map[int]uintptr{}, instance: inst, enabled: true, scale: 1}
	a.client.DecryptKey = unprotectAPIKey
	currentApp = a
	dpi := user32.NewProc("GetDpiForSystem")
	if dpi.Find() == nil {
		d, _, _ := dpi.Call()
		if d >= 96 {
			a.scale = float64(d) / 96
		}
	}
	a.theme = systemPalette()
	defer a.releaseDrawing()
	cursor, _, _ := pLoadCursor.Call(0, 32512)
	a.icon, e = loadAppIcon(inst, false)
	if e != nil {
		return e
	}
	defer pDestroyIcon.Call(a.icon)
	a.smallIcon, e = loadAppIcon(inst, true)
	if e != nil {
		return e
	}
	defer pDestroyIcon.Call(a.smallIcon)
	proc := syscall.NewCallback(windowProc)
	className := u16("TypeNextWindow")
	wc := windowClass{Size: uint32(unsafe.Sizeof(windowClass{})), Style: 3, Proc: proc, Instance: inst, Icon: a.icon, Cursor: cursor, ClassName: className, SmallIcon: a.smallIcon}
	if v, _, err := pRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); v == 0 {
		return fmt.Errorf("register window: %v", err)
	}
	a.window, e = a.createSettingsWindow("TypeNext — writing completion", 100, 70, 732, 0)
	if a.window == 0 {
		return fmt.Errorf("create settings window: %v", e)
	}
	a.hotkeys = core.NewHotkeySet(windowsHotkeyRegistrar{window: a.window})
	defer a.hotkeys.Close()
	a.buildSettings()
	a.refreshModelProfiles()
	a.overlay, _, e = pCreateWindowEx.Call(0x08000088, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(u16("TypeNext suggestion"))), 0x80000000, 0, 0, uintptr(a.s(560)), uintptr(a.s(180)), 0, 0, inst, 0)
	if a.overlay == 0 {
		return fmt.Errorf("create suggestion window: %v", e)
	}
	a.trackWindow(a.overlay, 0)
	a.frameOverlay()
	a.trayMessageValue()
	a.addTray()
	defer a.removeTray()
	// A registration conflict is nonfatal.
	// Shortcuts can be changed even when all configured global keys are unavailable.
	a.applyHotkeys()
	keyboard, _, e := pSetWindowsHookEx.Call(13, syscall.NewCallback(keyboardProc), inst, 0)
	if keyboard == 0 {
		return fmt.Errorf("cannot install keyboard activity hook: %v", e)
	}
	defer pUnhookWindowsHookEx.Call(keyboard)
	mouse, _, e := pSetWindowsHookEx.Call(14, syscall.NewCallback(mouseProc), inst, 0)
	if mouse == 0 {
		return fmt.Errorf("cannot install mouse activity hook: %v", e)
	}
	defer pUnhookWindowsHookEx.Call(mouse)
	pSetTimer.Call(a.window, 1, 150, 0)
	defer pKillTimer.Call(a.window, 1)
	a.setStatusLevel(a.connectionLevel(), "Ready. Test model uses a fixed sample. "+a.connectionSummary())
	if warning := a.hotkeyWarning(); warning != "" {
		a.setWarning("TypeNext started. " + warning)
	}
	if configErr != nil {
		a.setError("Your configuration could not be loaded; safe defaults are active. " + configErr.Error())
	}
	pShowWindow.Call(a.window, 5)
	var m msg
	for {
		ret, _, e := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) == -1 {
			return fmt.Errorf("message loop: %v", e)
		}
		if ret == 0 {
			break
		}
		// Provide normal keyboard navigation for settings without taking Tab away
		// from the test pad or another application.
		dialog := uintptr(0)
		if m.Window == a.window || a.isSettingsChild(m.Window) {
			dialog = a.window
		}
		if a.hotkeyWindow != 0 {
			child, _, _ := pIsChild.Call(a.hotkeyWindow, m.Window)
			if m.Window == a.hotkeyWindow || child != 0 {
				dialog = a.hotkeyWindow
			}
		}
		if a.apiWindow != 0 {
			child, _, _ := pIsChild.Call(a.apiWindow, m.Window)
			if m.Window == a.apiWindow || child != 0 {
				dialog = a.apiWindow
			}
		}
		if dialog != 0 {
			handled, _, _ := pIsDialogMessage.Call(dialog, uintptr(unsafe.Pointer(&m)))
			if handled != 0 {
				continue
			}
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	a.invalidate(false)
	return nil
}

func (a *app) isSettingsChild(w uintptr) bool {
	ok, _, _ := pIsChild.Call(a.window, w)
	return ok != 0
}

// Control coordinates use unscaled client-area pixels relative to the parent.
func (a *app) control(class, text string, id, x, y, w, h int, style uintptr) uintptr {
	return a.controlIn(a.window, class, text, id, x, y, w, h, style)
}
func (a *app) controlIn(parent uintptr, class, text string, id, x, y, w, h int, style uintptr) uintptr {
	ex := uintptr(0)
	if class == "EDIT" {
		ex = 0x200
	}
	scale := a.scaleOf(parent)
	child, _, _ := pCreateWindowEx.Call(ex, uintptr(unsafe.Pointer(u16(class))), uintptr(unsafe.Pointer(u16(text))), 0x50000000|style, uintptr(scaled(x, scale)), uintptr(scaled(y, scale)), uintptr(scaled(w, scale)), uintptr(max(1, scaled(h, scale))), parent, uintptr(id), a.instance, 0)
	a.place(child, placement{x: x, y: y, w: w, h: h})
	a.setFont(child, bodyFont)
	if a.theme.dark {
		a.themeControl(child)
	}
	if id != 0 {
		a.controls[id] = child
	}
	return child
}
func (a *app) label(text string, x, y, w, h int) uintptr {
	return a.control("STATIC", text, 0, x, y, w, h, 0)
}
func (a *app) button(text string, id, x, y, w int) {
	a.control("BUTTON", text, id, x, y, w, 32, 0x10000)
}
func (a *app) checkbox(text string, id, x, y, w int, checked bool) {
	h := a.control("BUTTON", text, id, x, y, w, 26, 0x10003)
	if checked {
		pSendMessage.Call(h, 0xf1, 1, 0)
	}
}
func (a *app) separator(x, y, w int) {
	a.separatorIn(a.window, x, y, w)
}

func (a *app) buildSettings() {
	h := a.label("TypeNext", 24, 20, 280, 36)
	a.setFont(h, headingFont)
	a.button("Shortcuts…", idHotkeys, 376, 24, 128)
	a.button("Pause", idPause, 520, 24, 96)
	a.button("Quit", idQuit, 632, 24, 96)
	a.refreshPauseUI()
	a.label("Writing completion  /  Local model or API  /  "+core.Version, 24, 64, 704, 24)
	a.separator(24, 96, 704)
	a.sectionLabel(a.window, "1  Connect a model", 24, 118, 704, 24)
	a.label("Saved model", 24, 156, 100, 24)
	a.control("COMBOBOX", "", ctrlSavedModel, 132, 152, 296, 240, 0x10003)
	a.button("API settings…", idAPI, 444, 150, 140)
	a.button("New model", idAPINew, 600, 150, 128)
	a.connectionLabel = a.statusText(a.window, "", 0, 24, 196, 704, 44)
	a.sectionLabel(a.window, "2  Choose the interaction", 24, 256, 704, 24)
	a.checkbox("Automatic suggestions after a typing pause", ctrlAuto, 24, 288, 704, a.cfg.Auto)
	a.checkbox("Tab accepts a finished suggestion (recommended)", ctrlTab, 24, 320, 704, a.cfg.AcceptTab)
	// Three equal 224-pixel groups, separated by 16-pixel gutters.
	a.label("Pause (ms)", 24, 368, 100, 24)
	a.control("EDIT", strconv.Itoa(a.cfg.DebounceMS), ctrlPause, 132, 364, 116, 28, 0x12000)
	a.label("Before caret", 264, 368, 100, 24)
	a.control("EDIT", strconv.Itoa(a.cfg.PrefixChars), ctrlPrefix, 372, 364, 116, 28, 0x12000)
	a.label("After caret", 504, 368, 100, 24)
	a.control("EDIT", strconv.Itoa(a.cfg.SuffixChars), ctrlSuffix, 612, 364, 116, 28, 0x12000)
	a.sectionLabel(a.window, "3  Approve applications", 24, 412, 250, 24)
	a.button("Add running app…", idAddApp, 564, 404, 164)
	a.control("EDIT", strings.Join(a.cfg.AllowedApps, "\r\n"), ctrlAllowed, 24, 444, 704, 80, 0x211044)
	h = a.label("One .exe name per line. Only approved apps are read. Password fields are skipped. No clipboard, OCR, or text logs.", 24, 536, 704, 20)
	a.setFont(h, smallFont)
	a.separator(24, 572, 704)
	a.button("Test model", idTest, 24, 588, 164)
	a.button("Open test pad", idPad, 204, 588, 164)
	a.button("Inspect in 3s", idInspect, 384, 588, 164)
	a.button("Save settings", idSave, 564, 588, 164)
	a.statusLabel = a.statusText(a.window, "", 0, 24, 636, 704, 44)
	a.shortcutLabel = a.statusText(a.window, "", 0, 24, 680, 704, 28)
	a.refreshPending()
}
func windowText(w uintptr) string {
	n, _, _ := pGetWindowTextLength.Call(w)
	if n > 10000 {
		n = 10000
	}
	b := make([]uint16, int(n)+1)
	pGetWindowText.Call(w, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	return syscall.UTF16ToString(b)
}
func checked(w uintptr) bool { v, _, _ := pSendMessage.Call(w, 0xf0, 0, 0); return v == 1 }
func (a *app) readSettings() (core.Config, error) {
	c := a.cfg.Clone()
	var e error
	for _, field := range []struct {
		id  int
		dst *int
	}{{ctrlPause, &c.DebounceMS}, {ctrlPrefix, &c.PrefixChars}, {ctrlSuffix, &c.SuffixChars}} {
		*field.dst, e = strconv.Atoi(strings.TrimSpace(windowText(a.controls[field.id])))
		if e != nil {
			return c, errors.New("pause and context lengths must be whole numbers")
		}
	}
	c.Auto = checked(a.controls[ctrlAuto])
	c.AcceptTab = checked(a.controls[ctrlTab])
	c.AllowedApps = parseAllowedApps(windowText(a.controls[ctrlAllowed]))
	return c, nil
}
func (a *app) save() bool {
	c, e := a.readSettings()
	if e != nil {
		a.setError(e.Error())
		return false
	}
	if e = c.Validate(); e != nil {
		a.setError(e.Error())
		return false
	}
	if c.HasModelConnection() {
		if !a.approveRemote(&c, a.window) {
			return false
		}
		if e = c.SaveModelProfile(c.ActiveModelProfile); e != nil {
			a.setError(e.Error())
			return false
		}
	}
	if e = core.SaveConfig(a.configPath, c); e != nil {
		a.setError("Settings could not be saved: " + e.Error())
		return false
	}
	a.invalidate(false)
	a.cfg = c
	a.applyHotkeys()
	a.refreshConnectionUI()
	a.refreshPending()
	a.setStatusLevel(a.connectionLevel(), "Settings saved. "+a.connectionSummary())
	return true
}
func (a *app) post(f func()) {
	// Never block the Windows hook/message thread. Background operations can
	// wait briefly for the UI to drain; the bounded queue caps retained text.
	a.jobs <- f
	pPostMessage.Call(a.window, wmDispatch, 0, 0)
}

// Every stage of a request passes through the same UI-thread guard. In
// particular, a completed capture must not briefly show an old-window preview
// while waiting for the foreground timer to notice that focus changed.
func (a *app) postRequest(revision uint64, window uintptr, update func()) {
	a.post(func() { a.updateRequest(revision, window, foreground(), update) })
}

func (a *app) updateRequest(revision uint64, window, activeWindow uintptr, update func()) {
	// Every invalidation advances the revision. Ignore superseded callbacks
	// before checking focus so they cannot cancel a newer request.
	if a.revision.Load() != revision {
		return
	}
	if window == 0 || activeWindow != window {
		a.invalidate(false)
		return
	}
	update()
}

func (a *app) invalidate(arm bool) {
	a.revision.Add(1)
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.running = false
	a.snapshot = nil
	a.suggestion = ""
	a.candidateReady = false
	a.autoArmed = arm
	a.lastActivity = time.Now()
	a.hideOverlay()
}
func (a *app) request(manual bool) {
	if a.apiWindow != 0 {
		return
	} // Never complete from an API-key dialog.
	if err := a.cfg.CheckConsent(); err != nil {
		if manual {
			a.notify(levelError, err.Error())
		}
		return
	}
	if !manual && !a.cfg.AutomaticAllowed() {
		return
	}
	if !a.enabled {
		if manual {
			a.notify(levelWarning, "TypeNext is paused. Click Resume in the main window, use the tray action, or press your Pause shortcut.")
		}
		return
	}
	a.invalidate(false)
	window := foreground()
	if window == 0 {
		a.setWarning("Focus a textbox before requesting a continuation.")
		return
	}
	a.lastForeground = window
	rev := a.revision.Load()
	cfg := a.cfg
	pad := a.pad
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.running = true
	if cfg.IsRemote() {
		a.lastRemoteRequest = time.Now()
	}
	a.setStatus("Reading the focused textbox…")
	go func() {
		readCtx, readCancel := context.WithTimeout(ctx, 3*time.Second)
		snapshot, e := a.worker.CaptureInitial(readCtx, cfg, pad)
		readCancel()
		if e != nil {
			a.postRequest(rev, window, func() {
				a.running = false
				a.setError(e.Error())
				if manual {
					a.notify(levelError, e.Error())
				}
			})
			return
		}
		// Capture runs off-thread and can finish after focus moved,
		// before the UI timer or a queued hook callback has invalidated this request.
		// Never send context from that new window to the model.
		if ctx.Err() != nil || a.revision.Load() != rev || uintptr(snapshot.Window) != window || foreground() != window {
			a.postRequest(rev, window, func() { a.invalidate(false) })
			return
		}
		if strings.TrimSpace(snapshot.Prefix) == "" {
			a.postRequest(rev, window, func() {
				a.running = false
				a.setWarning("Type a few words before requesting a continuation.")
			})
			return
		}
		a.postRequest(rev, window, func() {
			a.snapshot = &snapshot
			title, detail := "Generating locally…", "The first request may need to load the model."
			if cfg.IsRemote() {
				u, _ := cfg.RequestURL()
				title, detail = "Generating via API…", "Sending approved context to "+u.Host
			}
			a.showOverlay(snapshot, overlayWorking, cfg.Model, title+"\n"+detail, overlayHint{[]string{"Esc"}, "cancel"}, overlayHint{text: "Never inserted automatically"})
		})
		last := time.Time{}
		result, e := a.client.Complete(ctx, cfg, snapshot, func(partial string) {
			if partial == "" || time.Since(last) < 100*time.Millisecond {
				return
			}
			last = time.Now()
			a.postRequest(rev, window, func() {
				a.showOverlay(snapshot, overlayWorking, cfg.Model, partial, dismissHint, overlayHint{text: "Writing…"})
			})
		})
		if e != nil {
			a.postRequest(rev, window, func() {
				if errors.Is(e, context.Canceled) {
					a.invalidate(false)
					return
				}
				a.failSuggestion(snapshot, cfg.Model, "Could not finish the suggestion: "+e.Error())
			})
			return
		}
		// A second read catches edits/focus changes that did not generate a key event.
		a.postRequest(rev, window, func() {
			a.showOverlay(snapshot, overlayWorking, cfg.Model, result, dismissHint, overlayHint{text: "Checking textbox…"})
		})
		checkCtx, checkCancel := context.WithTimeout(ctx, 3*time.Second)
		fresh, e := verifySuggestionContext(checkCtx, snapshot, func(ctx context.Context) (core.TextContext, error) {
			return a.worker.Capture(ctx, cfg, pad)
		})
		checkCancel()
		a.postRequest(rev, window, func() {
			a.running = false
			if e != nil {
				a.failSuggestion(snapshot, cfg.Model, "Could not verify the suggestion: "+e.Error())
				return
			}
			a.snapshot = &fresh
			a.suggestion = result
			a.candidateReady = true
			a.showOverlay(fresh, overlayReady, cfg.Model, result, a.acceptHint()...)
			a.setStatus(fmt.Sprintf("Suggestion ready for %s. %d characters before / %d after the caret.", fresh.Process, len([]rune(fresh.Prefix)), len([]rune(fresh.Suffix))))
		})
	}()
}
func (a *app) accept() {
	if !a.candidateReady || a.snapshot == nil {
		return
	}
	snapshot, text, cfg, pad := *a.snapshot, a.suggestion, a.cfg, a.pad
	acceptVK := a.hotkeys.Active(core.HotkeyAccept).VK
	if foreground() != uintptr(snapshot.Window) {
		a.invalidate(false)
		return
	}
	rev := a.revision.Load()
	a.candidateReady = false
	a.hideOverlay()
	a.running = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if a.cancel != nil {
		a.cancel()
	}
	a.cancel = cancel
	go func() {
		defer cancel()
		e := a.worker.Insert(ctx, cfg, pad, snapshot, text, &a.revision, rev, acceptVK)
		a.post(func() {
			if a.revision.Load() == rev {
				a.invalidate(false)
				if e != nil {
					a.notify(levelError, e.Error())
				} else {
					a.setStatus("Continuation inserted. TypeNext did not press Enter or send a message.")
				}
			}
		})
	}()
}
func (a *app) toggle() {
	a.enabled = !a.enabled
	a.invalidate(false)
	a.refreshPauseUI()
	a.updateTray()
	if a.enabled {
		a.notify(levelInfo, "TypeNext resumed. Only approved textboxes can be read.")
	} else {
		a.notify(levelWarning, "TypeNext paused. No textbox is being read.")
	}
}

func (a *app) refreshPauseUI() {
	if button := a.controls[idPause]; button != 0 {
		setControlText(button, a.pauseAction())
	}
}

// The main button and tray menu name the action that a click performs.
func (a *app) pauseAction() string {
	if a.enabled {
		return "Pause"
	}
	return "Resume"
}
func (a *app) tick() {
	fg := foreground()
	a.observeForeground(fg)
	if !a.inspectAt.IsZero() && time.Now().After(a.inspectAt) {
		a.inspectAt = time.Time{}
		a.inspect()
	}
	if a.automaticDue(time.Now(), false) && !modifiersDown() {
		_, process, e := processOf(fg)
		if e == nil && (fg == a.pad || a.cfg.Allows(process)) {
			// Pausing during composition must not consume the only automatic attempt.
			// Keep it armed until the IME has committed its text.
			if composing(fg) {
				return
			}
			a.autoArmed = false
			a.request(false)
		} else {
			a.autoArmed = false
		}
	}
}

// startModelTest uses the active saved connection and never saves other edits.
func (a *app) startModelTest() {
	if a.testRunning {
		a.setStatus("A model test is already running.")
		a.apiMessage(levelInfo, "A model test is already running.")
		return
	}
	if err := a.cfg.CheckConsent(); err != nil {
		a.setError(err.Error())
		a.apiMessage(levelError, err.Error())
		return
	}
	a.testRunning = true
	message := "Testing with a fixed sample sentence; no app text is read. API usage may be charged."
	a.setStatus(message)
	a.apiMessage(levelInfo, message)
	cfg := a.cfg.Clone()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.TimeoutSeconds)*time.Second)
		defer cancel()
		result, err := a.client.Complete(ctx, cfg, core.TextContext{Prefix: "The main advantage of clear writing is "}, nil)
		a.post(func() {
			a.testRunning = false
			oldURL, _ := cfg.RequestURL()
			newURL, _ := a.cfg.RequestURL()
			if newURL == nil || oldURL == nil || newURL.String() != oldURL.String() || cfg.Model != a.cfg.Model || cfg.ActiveModelProfile != a.cfg.ActiveModelProfile {
				a.apiMessage(levelWarning, "Test finished for previous settings. Test the current connection separately.")
				return
			}
			level, text := levelInfo, "API responded: "+result
			if err != nil {
				level, text = levelError, "Test failed: "+err.Error()
			}
			a.setStatusLevel(level, text)
			a.apiMessage(level, text)
		})
	}()
}
func (a *app) inspect() {
	cfg, pad := a.cfg, a.pad
	a.invalidate(false)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		detail, e := a.worker.Inspect(ctx, cfg, pad)
		a.post(func() {
			if e != nil {
				a.setError(e.Error())
				if detail == "" {
					detail = e.Error()
				}
			}
			pMessageBox.Call(a.window, uintptr(unsafe.Pointer(u16(detail))), uintptr(unsafe.Pointer(u16("TypeNext — textbox inspection"))), 0x40)
		})
	}()
}
func (a *app) openPad() {
	if a.pad != 0 {
		pShowWindow.Call(a.pad, 5)
		pSetForegroundWindow.Call(a.pad)
		pSetFocus.Call(a.padEdit)
		return
	}
	const style = 0x00CF0000
	bounds, err := framedWindowBounds(style, 0, 0, a.scale)
	if err != nil {
		a.setError(fmt.Sprintf("Cannot size test pad: %v", err))
		return
	}
	a.pad, _, err = pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(u16("TypeNextWindow"))), uintptr(unsafe.Pointer(u16("TypeNext test pad — suggest: "+a.hotkeyLabel(core.HotkeySuggest)))), style, 150, 100, uintptr(bounds.Right-bounds.Left), uintptr(a.s(460)), 0, 0, a.instance, 0)
	if a.pad == 0 {
		a.setError(fmt.Sprintf("Cannot open test pad: %v", err))
		return
	}
	scale := a.trackWindow(a.pad, 0).scale
	if scale != a.scale {
		if bounds, err = framedWindowBounds(style, 0, 0, scale); err == nil {
			pSetWindowPos.Call(a.pad, 0, 0, 0, uintptr(bounds.Right-bounds.Left), uintptr(scaled(460, scale)), 0x16) // NOMOVE | NOZORDER | NOACTIVATE
		}
	}
	a.themeWindow(a.pad)
	sample := "This is existing text in the editor. TypeNext should read it even though it was not typed through TypeNext.\r\n\r\nDifferential privacy provides a mathematical definition of privacy. One important consideration is "
	a.padEdit, err = createPadEdit(a.pad, a.instance, scaled(10, scale), sample)
	if err != nil {
		a.forgetWindow(a.pad)
		pDestroyWindow.Call(a.pad)
		a.pad = 0
		a.setError(fmt.Sprintf("Cannot open test pad: %v", err))
		return
	}
	pSendMessage.Call(a.padEdit, 0x30, a.font(bodyFont, scale), 1)
	if a.theme.dark {
		a.themeControl(a.padEdit)
	}
	pShowWindow.Call(a.pad, 5)
	pSetForegroundWindow.Call(a.pad)
	pSetFocus.Call(a.padEdit)
	pSendMessage.Call(a.padEdit, 0xb1, ^uintptr(0), ^uintptr(0)) // EM_SETSEL: caret at end.
}

func windowProc(w uintptr, m uint32, wp, lp uintptr) uintptr {
	a := currentApp
	if a == nil {
		v, _, _ := pDefWindowProc.Call(w, uintptr(m), wp, lp)
		return v
	}
	switch m {
	case 0x14: // WM_ERASEBKGND
		if w != a.overlay {
			a.eraseBackground(w, wp)
		}
		return 1
	case 0x133, 0x134, 0x135, 0x138: // WM_CTLCOLOREDIT, LISTBOX, BTN, STATIC
		if brush, ok := a.controlColors(m, wp, lp); ok {
			return brush
		}
	case 0x4e: // WM_NOTIFY
		if result, ok := a.drawCheckbox(*(**customDraw)(unsafe.Pointer(&lp))); ok {
			return result
		}
	case 0x15, 0x1a, 0x31a: // WM_SYSCOLORCHANGE, WM_SETTINGCHANGE, WM_THEMECHANGED
		a.refreshTheme()
	case 0x2e0: // WM_DPICHANGED
		a.changeDPI(w, uint32(wp&0xffff), **(**rect)(unsafe.Pointer(&lp)))
		return 0
	case 0x2e4: // WM_GETDPISCALEDSIZE
		if a.scaledWindowSize(w, uint32(wp), *(**struct{ W, H int32 })(unsafe.Pointer(&lp))) {
			return 1
		}
	}
	if m == a.trayMessage && m != 0 {
		a.addTray()
		return 0
	}
	if w == a.overlay && w != 0 {
		switch m {
		case 0x21:
			return 4 // MA_NOACTIVATEANDEAT: clicking the preview never changes focus.
		case 0xf:
			a.paintOverlay(w)
			return 0
		}
	}
	if w == a.apiWindow && w != 0 {
		switch m {
		case 0x10:
			a.closeAPI()
			return 0
		case 0x111:
			id, notice := int(wp&0xffff), int((wp>>16)&0xffff)
			switch id {
			case idAPIApply:
				a.saveAPI()
			case idAPITest:
				if !a.testRunning && a.saveAPI() {
					a.startModelTest()
				}
			case idModelRemove:
				a.removeModelProfile()
			case idAPIClose, 2:
				a.closeAPI()
			case ctrlAPIEndpoint:
				if notice == 0x300 {
					a.updateAPIKeyStatus()
				}
			case ctrlAPIProvider:
				if notice == 1 {
					a.updateAPIKeyStatus()
				}
			}
			return 0
		}
	}
	if w == a.hotkeyWindow && w != 0 {
		switch m {
		case 0x10:
			a.closeShortcuts()
			return 0
		case 0x111:
			switch int(wp & 0xffff) {
			case idHotkeyApply:
				a.saveShortcuts()
			case idHotkeyDefaults:
				a.resetShortcutFields()
			case idHotkeyClose, 2:
				a.closeShortcuts() // dialog Escape
			}
			return 0
		}
	}

	if w == a.pad && w != 0 {
		if m == 0x10 {
			a.invalidate(false)
			a.forgetWindow(w)
			pDestroyWindow.Call(w)
			a.pad = 0
			a.padEdit = 0
			return 0
		}
		if m == 5 && a.padEdit != 0 {
			resizePadEdit(w, a.padEdit, scaled(10, a.scaleOf(w)))
			return 0
		}
	}
	if w == a.window && w != 0 {
		switch m {
		case wmDispatch:
			for {
				select {
				case f := <-a.jobs:
					f()
				default:
					return 0
				}
			}
		case wmTray:
			switch uint32(lp) {
			case 0x203:
				a.showSettings()
			case 0x205, 0x7b:
				a.trayMenu()
			}
			return 0
		case 0x312:
			switch wp {
			case 1:
				a.request(true)
			case 2:
				a.accept()
			case 3:
				a.toggle()
			}
			return 0
		case 0x113:
			a.tick()
			return 0
		case 0x111:
			id, notice := int(wp&0xffff), int((wp>>16)&0xffff)
			switch id {
			case ctrlSavedModel:
				if notice == 1 { // CBN_SELCHANGE
					a.selectModelProfile()
				}
			case ctrlPause, ctrlPrefix, ctrlSuffix, ctrlAllowed:
				if notice == 0x300 { // EN_CHANGE
					a.refreshPending()
				}
			case ctrlAuto, ctrlTab:
				if notice == 0 { // BN_CLICKED
					a.refreshPending()
				}
			case idAddApp:
				a.chooseRunningApp()
			case idAPI, idAPINew:
				a.openAPI(id == idAPINew)
			case idHotkeys:
				a.openShortcuts()
			case idSave:
				a.save()
			case idTest:
				a.startModelTest()
			case idInspect:
				a.inspectAt = time.Now().Add(3 * time.Second)
				message := "Switch to the target textbox now. Inspection starts in 3 seconds and sends nothing to the model."
				if a.pendingEdits() {
					message += " Unsaved changes are not used."
				}
				a.setStatus(message)
			case idPad:
				a.openPad()
			case idQuit:
				a.quit()
			case idPause:
				a.toggle()
			}
			return 0
		case 0x10:
			if a.resolvePending(a.askPending) {
				pShowWindow.Call(a.window, 0)
			}
			return 0
		case 2:
			pPostQuitMessage.Call(0)
			return 0
		}
	}
	v, _, _ := pDefWindowProc.Call(w, uintptr(m), wp, lp)
	return v
}

func keyboardProc(code int32, wp uintptr, k *keyboardHook) uintptr {
	a := currentApp
	if code >= 0 && a != nil && k.Flags&0x10 == 0 && a.consumeAcceptedTab(k.VK, wp) {
		return 1
	}
	if code >= 0 && a != nil && (wp == 0x100 || wp == 0x104) {
		if k.Flags&0x10 == 0 { // Ignore injected events; key contents are never stored.
			v := k.VK
			modifier := v == 0x10 || v == 0x11 || v == 0x12 || (v >= 0xa0 && v <= 0xa5) || v == 0x5b || v == 0x5c
			modifiers := currentModifiers()
			ownShortcut := a.hotkeys != nil && a.hotkeys.Matches(v, modifiers)
			if !modifier && !ownShortcut {
				if v == 0x09 && a.cfg.AcceptTab && a.candidateReady && a.snapshot != nil && modifiers == 0 && foreground() == uintptr(a.snapshot.Window) {
					// The callback must stay fast; validation and insertion run asynchronously.
					a.tabAcceptHeld = true
					pPostMessage.Call(a.window, 0x312, 2, 0)
					return 1
				}
				if v == 0x1b && a.dismissSuggestion() {
					return 1
				}
				a.keyboardActivity(v, modifiers, foreground())
			}
		}
	}
	ret, _, _ := pCallNextHookEx.Call(0, uintptr(code), wp, uintptr(unsafe.Pointer(k)))
	return ret
}

// A Tab press used for acceptance belongs to TypeNext until key-up. Otherwise
// key repeat reaches the editor and cancels insertion while Insert waits for
// the original Tab press to be released. Invalidation must not reset this flag.
func (a *app) consumeAcceptedTab(vk uint32, message uintptr) bool {
	if vk != 0x09 || !a.tabAcceptHeld {
		return false
	}
	switch message {
	case 0x100, 0x104: // WM_KEYDOWN, WM_SYSKEYDOWN
		return true
	case 0x101, 0x105: // WM_KEYUP, WM_SYSKEYUP
		a.tabAcceptHeld = false
		return true
	}
	return false
}

func mouseProc(code int32, wp, lp uintptr) uintptr {
	if code >= 0 && currentApp != nil {
		switch wp {
		case 0x201, 0x204, 0x207, 0x20a, 0x20b, 0x20e:
			currentApp.invalidate(false)
		}
	}
	ret, _, _ := pCallNextHookEx.Call(0, uintptr(code), wp, lp)
	return ret
}

func (a *app) trayMessageValue() {
	v, _, _ := pRegisterWindowMessage.Call(uintptr(unsafe.Pointer(u16("TaskbarCreated"))))
	a.trayMessage = uint32(v)
}
func (a *app) trayTip() string {
	if !a.enabled {
		return "TypeNext — paused"
	}
	return "TypeNext — local or API completion"
}
func (a *app) trayData() notifyIconData {
	d := notifyIconData{Size: uint32(unsafe.Sizeof(notifyIconData{})), Window: a.window, ID: 1, Flags: 7, Callback: wmTray, Icon: a.smallIcon}
	copy(d.Tip[:], syscall.StringToUTF16(a.trayTip()))
	return d
}
func (a *app) addTray()    { d := a.trayData(); pShellNotifyIcon.Call(0, uintptr(unsafe.Pointer(&d))) }
func (a *app) updateTray() { d := a.trayData(); pShellNotifyIcon.Call(1, uintptr(unsafe.Pointer(&d))) }
func (a *app) removeTray() { d := a.trayData(); pShellNotifyIcon.Call(2, uintptr(unsafe.Pointer(&d))) }
func (a *app) notify(level severity, s string) {
	a.setStatusLevel(level, s)
	d := a.trayData()
	d.Flags = 0x10
	d.InfoFlags = uint32(level) + 1 // NIIF_INFO, NIIF_WARNING, NIIF_ERROR
	copy(d.InfoTitle[:], syscall.StringToUTF16("TypeNext"))
	v := syscall.StringToUTF16(core.Head(s, 180))
	copy(d.Info[:], v)
	pShellNotifyIcon.Call(1, uintptr(unsafe.Pointer(&d)))
}
func (a *app) showSettings() { pShowWindow.Call(a.window, 9); pSetForegroundWindow.Call(a.window) }
func (a *app) trayMenu() {
	menu, _, _ := pCreatePopupMenu.Call()
	defer pDestroyMenu.Call(menu)
	for _, item := range []struct {
		id   int
		text string
	}{{idSave, "Open settings"}, {idAPI, "API settings…"}, {idHotkeys, "Shortcuts…"}, {idPad, "Open test pad"}, {idPause, a.pauseAction()}, {idQuit, "Quit TypeNext"}} {
		pAppendMenu.Call(menu, 0, uintptr(item.id), uintptr(unsafe.Pointer(u16(item.text))))
	}
	var p point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	pSetForegroundWindow.Call(a.window)
	choice, _, _ := pTrackPopupMenu.Call(menu, 0x100|2, uintptr(p.X), uintptr(p.Y), 0, a.window, 0)
	if choice == idSave {
		a.showSettings()
	} else if choice != 0 {
		pPostMessage.Call(a.window, 0x111, choice, 0)
	}
	pPostMessage.Call(a.window, 0, 0, 0)
}

// overlayState separates text that can be inserted from progress and failures.
type overlayState int

const (
	overlayWorking overlayState = iota
	overlayReady
	overlayFailed
)

// overlayHint is one footer entry: alternative keys, then what they do.
type overlayHint struct {
	keys []string
	text string
}

var dismissHint = overlayHint{[]string{"Esc"}, "dismiss"}

func (a *app) hideOverlay() {
	if a.overlay != 0 && (a.overlayModel != "" || a.overlayText != "" || len(a.overlayHints) != 0) {
		pShowWindow.Call(a.overlay, 0)
	}
	a.overlayState = overlayWorking
	a.overlayModel = ""
	a.overlayText = ""
	a.overlayHints = nil
	a.overlayWidth = 0
}

// frameOverlay asks Windows 11 for rounded corners, which include a shadow.
// Earlier versions refuse, and drawOverlay then paints a square outline.
func (a *app) frameOverlay() {
	round, border := uint32(2), uint32(a.theme.overlayBorder)                            // DWMWCP_ROUND
	hr, _, _ := pDwmSetAttribute.Call(a.overlay, 33, uintptr(unsafe.Pointer(&round)), 4) // DWMWA_WINDOW_CORNER_PREFERENCE
	if hr == 0 {
		hr, _, _ = pDwmSetAttribute.Call(a.overlay, 34, uintptr(unsafe.Pointer(&border)), 4) // DWMWA_BORDER_COLOR
	}
	a.overlayFramed = hr == 0
}

// overlayContent returns the side padding and the widest usable text row.
func (a *app) overlayContent() (padding, maximum int) {
	padding = a.px(16)
	return padding, a.px(560) - 2*padding
}

// px scales a preview dimension for the monitor that shows the caret.
func (a *app) px(v int) int { return scaled(v, a.scaleOf(a.overlay)) }

// Unscaled preview dimensions shared by overlaySize and drawOverlay.
const (
	overlayTextTop      = 12
	overlayTextBottom   = 12
	overlayFooterHeight = 34
	overlayModelGap     = 20
)

// drawLine draws one line of text, or only measures it when flags has DT_CALCRECT.
func drawLine(dc uintptr, text string, r rect, font, color, flags uintptr) rect {
	old, _, _ := pSelectObject.Call(dc, font)
	defer pSelectObject.Call(dc, old)
	pSetTextColor.Call(dc, color)
	pDrawText.Call(dc, uintptr(unsafe.Pointer(u16(text))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags|0x20|0x800) // SINGLELINE | NOPREFIX
	return r
}

// layoutHints walks the footer entries from left to right and returns their
// total width. With paint set, it also draws them inside row.
func (a *app) layoutHints(dc uintptr, hints []overlayHint, row rect, paint bool) int {
	font := a.font(smallFont, a.scaleOf(a.overlay))
	x := row.Left
	text := func(s string, inset int32, color uintptr) {
		width := drawLine(dc, s, rect{}, font, color, 0x400).Right // CALCRECT
		if paint {
			r := rect{x + inset, row.Top, min(x+inset+width, row.Right), row.Bottom}
			drawLine(dc, s, r, font, color, 0x4|0x8000) // VCENTER | END_ELLIPSIS
		}
		x += width + 2*inset
	}
	for i, hint := range hints {
		if i > 0 {
			x += int32(a.px(14))
		}
		for j, key := range hint.keys {
			colors, border := a.theme.overlayKey, a.theme.overlayBorder
			if i == 0 && j == 0 && a.overlayState == overlayReady {
				colors, border = a.theme.overlayAccept, a.theme.overlayAccept.background
			}
			inset := int32(a.px(6))
			if paint {
				width := drawLine(dc, key, rect{}, font, colors.text, 0x400).Right + 2*inset
				height := int32(a.px(20))
				top := row.Top + (row.Bottom-row.Top-height)/2
				a.drawKeycap(dc, rect{x, top, x + width, top + height}, colors.background, border)
			}
			text(key, inset, colors.text)
			x += int32(a.px(5))
		}
		text(hint.text, 0, a.theme.overlayFooter.text)
	}
	return int(x - row.Left)
}

func (a *app) drawKeycap(dc uintptr, r rect, fill, border uintptr) {
	pen, _, _ := pCreatePen.Call(0, uintptr(max(1, a.px(1))), border)
	defer pDeleteObject.Call(pen)
	oldPen, _, _ := pSelectObject.Call(dc, pen)
	defer pSelectObject.Call(dc, oldPen)
	oldBrush, _, _ := pSelectObject.Call(dc, a.solidBrush(fill))
	defer pSelectObject.Call(dc, oldBrush)
	corner := uintptr(a.px(6))
	pRoundRect.Call(dc, uintptr(int64(r.Left)), uintptr(int64(r.Top)), uintptr(int64(r.Right)), uintptr(int64(r.Bottom)), corner, corner)
}

// overlaySize fits the preview to its text and footer row, up to 560 pixels.
// Measuring uses the same fonts and wrapping as drawOverlay. The width never
// shrinks while a preview is visible, so streamed text does not make it jitter.
func (a *app) overlaySize(model, text string, hints []overlayHint) (width, height int) {
	dc, _, _ := pGetDC.Call(a.overlay)
	defer pReleaseDC.Call(a.overlay, dc)
	padding, maximum := a.overlayContent()
	body, small := a.font(bodyFont, a.scaleOf(a.overlay)), a.font(smallFont, a.scaleOf(a.overlay))
	content := rect{Right: int32(maximum)}
	old, _, _ := pSelectObject.Call(dc, body)
	pDrawText.Call(dc, uintptr(unsafe.Pointer(u16(text))), ^uintptr(0), uintptr(unsafe.Pointer(&content)), 0x10|0x400|0x800) // WORDBREAK | CALCRECT | NOPREFIX
	pSelectObject.Call(dc, old)
	row := a.layoutHints(dc, hints, rect{}, false)
	if model != "" {
		modelWidth := int(drawLine(dc, model, rect{}, small, 0, 0x400).Right)
		row += a.px(overlayModelGap) + min(modelWidth, maximum/3)
	}
	width = max(min(max(int(content.Right), row), maximum)+2*padding, a.overlayWidth)
	height = min(int(content.Bottom)+a.px(overlayTextTop)+a.px(overlayTextBottom)+a.px(overlayFooterHeight), a.px(420))
	return width, height
}
func (a *app) showOverlay(s core.TextContext, state overlayState, model, text string, hints ...overlayHint) {
	a.overlayState = state
	a.overlayModel = model
	a.overlayText = text
	a.overlayHints = hints
	if a.overlay == 0 {
		return
	}
	caretRect := rect{s.X, s.Y, s.X + 2, s.Y + 2}
	monitor, _, _ := pMonitorFromRect.Call(uintptr(unsafe.Pointer(&caretRect)), 2)
	if layout := a.layouts[a.overlay]; layout != nil {
		if scale := a.monitorScale(monitor); scale != layout.scale {
			layout.scale = scale
			a.overlayWidth = 0
		}
	}
	width, height := a.overlaySize(model, text, hints)
	a.overlayWidth = width
	x, y := int(s.X), int(s.Y)+a.px(6)
	mi := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
	if ok, _, _ := pGetMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&mi))); ok != 0 {
		if x+width > int(mi.Work.Right) {
			x = int(mi.Work.Right) - width - 8
		}
		if x < int(mi.Work.Left) {
			x = int(mi.Work.Left) + 8
		}
		if y+height > int(mi.Work.Bottom) {
			y = int(s.Y-s.CaretHeight) - height - a.px(6)
		}
		if y < int(mi.Work.Top) {
			y = int(mi.Work.Top) + 8
		}
	}
	pSetWindowPos.Call(a.overlay, ^uintptr(0), uintptr(int64(x)), uintptr(int64(y)), uintptr(width), uintptr(height), 0x50)
	pInvalidateRect.Call(a.overlay, 0, 1)
}

// paintOverlay copies a finished image to the screen in one step, because
// clearing the window for each streamed update would make the text flicker.
func (a *app) paintOverlay(w uintptr) {
	var ps paintStruct
	dc, _, _ := pBeginPaint.Call(w, uintptr(unsafe.Pointer(&ps)))
	defer pEndPaint.Call(w, uintptr(unsafe.Pointer(&ps)))
	var bounds rect
	pGetClientRect.Call(w, uintptr(unsafe.Pointer(&bounds)))
	buffer, _, _ := pCreateCompatibleDC.Call(dc)
	defer pDeleteDC.Call(buffer)
	bitmap, _, _ := pCreateCompatibleBitmap.Call(dc, uintptr(bounds.Right), uintptr(bounds.Bottom))
	if buffer == 0 || bitmap == 0 {
		pDeleteObject.Call(bitmap)
		a.drawOverlay(dc, bounds)
		return
	}
	defer pDeleteObject.Call(bitmap)
	old, _, _ := pSelectObject.Call(buffer, bitmap)
	defer pSelectObject.Call(buffer, old)
	a.drawOverlay(buffer, bounds)
	pBitBlt.Call(dc, 0, 0, uintptr(bounds.Right), uintptr(bounds.Bottom), buffer, 0, 0, 0x00cc0020) // SRCCOPY
}

func (a *app) drawOverlay(dc uintptr, bounds rect) {
	fill := func(r rect, color uintptr) {
		pFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), a.solidBrush(color))
	}
	line := int32(max(1, a.px(1)))
	footerTop := bounds.Bottom - int32(a.px(overlayFooterHeight))
	fill(bounds, a.theme.overlay.background)
	fill(rect{0, footerTop, bounds.Right, bounds.Bottom}, a.theme.overlayFooter.background)
	fill(rect{0, footerTop, bounds.Right, footerTop + line}, a.theme.overlayBorder)
	if !a.overlayFramed {
		for _, edge := range []rect{
			{0, 0, bounds.Right, line}, {0, bounds.Bottom - line, bounds.Right, bounds.Bottom},
			{0, 0, line, bounds.Bottom}, {bounds.Right - line, 0, bounds.Right, bounds.Bottom},
		} {
			fill(edge, a.theme.overlayBorder)
		}
	}
	pSetBkMode.Call(dc, 1)
	padding, maximum := a.overlayContent()
	pad := int32(padding)

	// Only text that can be inserted uses the full text color.
	pSetTextColor.Call(dc, [...]uintptr{overlayWorking: a.theme.overlayMuted, overlayReady: a.theme.overlay.text, overlayFailed: a.theme.overlayError}[a.overlayState])
	content := rect{pad, int32(a.px(overlayTextTop)), bounds.Right - pad, footerTop - int32(a.px(overlayTextBottom))}
	old, _, _ := pSelectObject.Call(dc, a.font(bodyFont, a.scaleOf(a.overlay)))
	pDrawText.Call(dc, uintptr(unsafe.Pointer(u16(a.overlayText))), ^uintptr(0), uintptr(unsafe.Pointer(&content)), 0x10|0x800|0x2000|0x8000) // WORDBREAK | NOPREFIX | EDITCONTROL | END_ELLIPSIS
	pSelectObject.Call(dc, old)

	// Reserve the key hints first so long model IDs cannot crowd out custom
	// insertion shortcuts.
	footer := rect{pad, footerTop + line, bounds.Right - pad, bounds.Bottom}
	used := int32(a.layoutHints(dc, a.overlayHints, footer, true))
	if a.overlayModel != "" {
		small, muted := a.font(smallFont, a.scaleOf(a.overlay)), a.theme.overlayFooter.text
		measured := drawLine(dc, a.overlayModel, rect{}, small, muted, 0x400)
		available := max(0, footer.Right-footer.Left-used-int32(a.px(overlayModelGap)))
		footer.Left = footer.Right - min(measured.Right, int32(maximum/3), available)
		drawLine(dc, a.overlayModel, footer, small, muted, 0x2|0x4|0x8000) // RIGHT | VCENTER | END_ELLIPSIS
	}
}

func ShowFatal(err error) {
	pMessageBox.Call(0, uintptr(unsafe.Pointer(u16(err.Error()))), uintptr(unsafe.Pointer(u16("TypeNext could not start"))), 0x10)
}

// Keep only one tray helper instance running per logon session.
func SingleInstance() (func(), bool) {
	name := u16("Local\\TypeNext-0.1")
	h, _, e := kernel32.NewProc("CreateMutexW").Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 || e == syscall.Errno(183) {
		if h != 0 {
			pCloseHandle.Call(h)
		}
		return func() {}, false
	}
	return func() { pCloseHandle.Call(h) }, true
}
