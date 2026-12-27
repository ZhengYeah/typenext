//go:build windows && amd64

package win

import (
	"os"
	"reflect"
	"testing"
	"time"
	"typenext/internal/core"
)

func saveEnabled(a *app) bool {
	enabled, _, _ := user32.NewProc("IsWindowEnabled").Call(a.controls[idSave])
	return enabled != 0
}

func TestSaveButtonFollowsPendingEdits(t *testing.T) {
	a := newModelProfileTestApp(t)
	previousApp := currentApp
	currentApp = a
	t.Cleanup(func() { currentApp = previousApp })
	if saveEnabled(a) || a.pendingEdits() {
		t.Fatal("a new window has nothing to save")
	}
	edited := func(id int, notice uintptr) {
		windowProc(a.window, 0x111, uintptr(id)|notice<<16, a.controls[id])
	}
	setControlText(a.controls[ctrlPause], "1500")
	edited(ctrlPause, 0x300)
	if !saveEnabled(a) {
		t.Fatal("an edited field did not enable Save settings")
	}
	setControlText(a.controls[ctrlPause], "1000")
	edited(ctrlPause, 0x300)
	if saveEnabled(a) {
		t.Fatal("undoing the edit left Save settings enabled")
	}
	setCheck(a.controls[ctrlAuto], true)
	edited(ctrlAuto, 0)
	if !saveEnabled(a) {
		t.Fatal("a checkbox did not enable Save settings")
	}
	if !a.save() || saveEnabled(a) || !a.cfg.Auto {
		t.Fatalf("saving did not apply the edit and disable the button: %s", windowText(a.statusLabel))
	}
	setControlText(a.controls[ctrlPrefix], "many")
	edited(ctrlPrefix, 0x300)
	if !saveEnabled(a) {
		t.Fatal("an invalid edit must stay visible as unsaved")
	}
}

func TestInspectAndModelTestDoNotSaveEdits(t *testing.T) {
	a := newModelProfileTestApp(t)
	previousApp := currentApp
	currentApp = a
	t.Cleanup(func() { currentApp = previousApp })
	before := a.cfg.Clone()
	setControlText(a.controls[ctrlAllowed], "editor.exe")
	a.testRunning = true // Exercise the button without contacting a model.
	windowProc(a.window, 0x111, idTest, a.controls[idTest])
	windowProc(a.window, 0x111, idInspect, a.controls[idInspect])
	if a.inspectAt.Before(time.Now()) {
		t.Fatal("inspection was not scheduled")
	}
	if !reflect.DeepEqual(a.cfg, before) {
		t.Fatal("a test or inspection applied unsaved edits")
	}
	if _, err := os.Stat(a.configPath); !os.IsNotExist(err) {
		t.Fatalf("a test or inspection wrote settings: %v", err)
	}
	if !a.pendingEdits() {
		t.Fatal("a test or inspection discarded unsaved edits")
	}
}

func TestPendingEditsAreResolvedBeforeClosing(t *testing.T) {
	const cancel = 2
	reply := func(value int) func() int { return func() int { return value } }
	a := newModelProfileTestApp(t)
	if !a.resolvePending(func() int { t.Fatal("asked without unsaved edits"); return cancel }) {
		t.Fatal("a window without edits did not close")
	}
	setControlText(a.controls[ctrlPause], "1500")
	if a.resolvePending(reply(cancel)) || windowText(a.controls[ctrlPause]) != "1500" || a.cfg.DebounceMS != 1000 {
		t.Fatal("Cancel must keep the window open and the edits pending")
	}
	if !a.resolvePending(reply(replyYes)) || a.cfg.DebounceMS != 1500 {
		t.Fatalf("Yes did not save: %s", windowText(a.statusLabel))
	}
	setControlText(a.controls[ctrlPause], "5")
	if a.resolvePending(reply(replyYes)) || a.cfg.DebounceMS != 1500 {
		t.Fatal("a failed save must keep the window open")
	}
	if level, _ := statusSeverity(a.statusLabel); level != levelError {
		t.Fatal("a failed save is not shown as an error")
	}
	setControlText(a.controls[ctrlAllowed], "editor.exe")
	setCheck(a.controls[ctrlTab], false)
	if !a.resolvePending(reply(replyNo)) || a.pendingEdits() || windowText(a.controls[ctrlPause]) != "1500" || !checked(a.controls[ctrlTab]) {
		t.Fatal("No must restore every saved value")
	}
	saved, err := core.LoadConfig(a.configPath)
	if err != nil || saved.DebounceMS != 1500 || !reflect.DeepEqual(saved.AllowedApps, a.cfg.AllowedApps) {
		t.Fatalf("saved settings = %+v, %v", saved, err)
	}
}
