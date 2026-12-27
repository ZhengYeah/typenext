//go:build windows && amd64

package win

import (
	"strconv"
	"strings"
	"typenext/internal/core"
	"unsafe"
)

// Main-window edits stay in their controls until Save settings is clicked.
// Tests, inspection, and the other dialogs never save or apply them.

func parseAllowedApps(text string) []string {
	var apps []string
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\r' || r == '\n' || r == ',' || r == ';' }) {
		if s := strings.ToLower(strings.TrimSpace(line)); s != "" {
			apps = append(apps, s)
		}
	}
	return apps
}

func sameMainSettings(a, b core.Config) bool {
	if a.Auto != b.Auto || a.AcceptTab != b.AcceptTab || a.DebounceMS != b.DebounceMS || a.PrefixChars != b.PrefixChars || a.SuffixChars != b.SuffixChars || len(a.AllowedApps) != len(b.AllowedApps) {
		return false
	}
	for i := range a.AllowedApps {
		if !strings.EqualFold(a.AllowedApps[i], b.AllowedApps[i]) {
			return false
		}
	}
	return true
}

func (a *app) pendingEdits() bool {
	c, err := a.readSettings()
	return err != nil || !sameMainSettings(c, a.cfg)
}

// refreshPending enables Save settings only while there is something to save.
func (a *app) refreshPending() {
	save := a.controls[idSave]
	if save == 0 {
		return // The controls are still being created.
	}
	pending := a.pendingEdits()
	if focus, _, _ := pGetFocus.Call(); !pending && focus == save {
		pSetFocus.Call(a.controls[idPad]) // A disabled button would strand keyboard focus.
	}
	enableControl(save, pending)
}

func (a *app) restoreSettings() {
	setControlText(a.controls[ctrlPause], strconv.Itoa(a.cfg.DebounceMS))
	setControlText(a.controls[ctrlPrefix], strconv.Itoa(a.cfg.PrefixChars))
	setControlText(a.controls[ctrlSuffix], strconv.Itoa(a.cfg.SuffixChars))
	setControlText(a.controls[ctrlAllowed], strings.Join(a.cfg.AllowedApps, "\r\n"))
	setCheck(a.controls[ctrlAuto], a.cfg.Auto)
	setCheck(a.controls[ctrlTab], a.cfg.AcceptTab)
	a.refreshPending()
}

const (
	replyYes = 6
	replyNo  = 7
)

// resolvePending runs before unsaved edits would be hidden or lost. It reports
// whether to continue; a canceled prompt or failed save keeps the window open.
func (a *app) resolvePending(ask func() int) bool {
	if !a.pendingEdits() {
		return true
	}
	switch ask() {
	case replyYes:
		return a.save()
	case replyNo:
		a.restoreSettings()
		return true
	}
	return false
}

func (a *app) askPending() int {
	if a.askingPending {
		return 0 // The tray menu can request Quit while this prompt is open.
	}
	a.askingPending = true
	defer func() { a.askingPending = false }()
	owner := a.window
	if a.apiWindow != 0 {
		owner = a.apiWindow // Closing a prompt re-enables its owner.
	}
	reply, _, _ := pMessageBox.Call(owner, uintptr(unsafe.Pointer(u16("Save your changes to the main settings?\n\nThey have not been applied yet. Choose No to discard them."))), uintptr(unsafe.Pointer(u16("TypeNext — unsaved changes"))), 0x33) // Yes/No/Cancel, warning icon.
	return int(reply)
}

func (a *app) quit() {
	if a.pendingEdits() {
		a.showSettings()
	}
	if !a.resolvePending(a.askPending) {
		return
	}
	a.invalidate(false)
	pPostQuitMessage.Call(0)
}
