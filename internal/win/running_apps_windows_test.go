//go:build windows && amd64

package win

import (
	"reflect"
	"strings"
	"testing"
)

func TestAddableAppsSkipsUnusableChoices(t *testing.T) {
	running := []runningApp{
		{"winword.exe", "Report"}, {"winword.exe", "Letter"}, {"notepad.exe", "Notes"},
		{"powershell.exe", "Terminal"}, {"keepassxc.exe", "Passwords"}, {"applicationframehost.exe", "Calculator"},
		{"screensaver.scr", "Screen"}, {"code.exe", "main.go"},
	}
	got := addableApps(running, []string{"NOTEPAD.exe"})
	want := []runningApp{{"code.exe", "main.go"}, {"winword.exe", "Report"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("choices = %+v, want %+v", got, want)
	}
}

func TestRunningAppMenuText(t *testing.T) {
	if got := (runningApp{"a.exe", "R&D\tplan"}).menuText(); got != "a.exe — R&&D plan" {
		t.Fatalf("menu text = %q", got)
	}
	if got := (runningApp{"a.exe", strings.Repeat("long ", 40)}).menuText(); len([]rune(got)) > 60 || !strings.HasSuffix(got, "…") {
		t.Fatalf("long menu text = %q", got)
	}
}

func TestAddedAppStaysUnapprovedUntilSaved(t *testing.T) {
	a := newModelProfileTestApp(t)
	for _, start := range []string{"notepad.exe", "notepad.exe\r\n"} {
		setControlText(a.controls[ctrlAllowed], start)
		a.addAllowedApp("code.exe")
		if got := parseAllowedApps(windowText(a.controls[ctrlAllowed])); !reflect.DeepEqual(got, []string{"notepad.exe", "code.exe"}) {
			t.Fatalf("list after adding to %q = %q", start, got)
		}
	}
	setControlText(a.controls[ctrlAllowed], "")
	a.addAllowedApp("code.exe")
	if got := windowText(a.controls[ctrlAllowed]); got != "code.exe" {
		t.Fatalf("list after adding to an empty list = %q", got)
	}
	if a.cfg.Allows("code.exe") || !saveEnabled(a) {
		t.Fatal("adding an app must wait for Save settings")
	}
	if !a.save() || !a.cfg.Allows("code.exe") {
		t.Fatalf("saving did not approve the app: %s", windowText(a.statusLabel))
	}
}
