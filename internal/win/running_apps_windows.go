//go:build windows && amd64

package win

import (
	"os"
	"sort"
	"strings"
	"syscall"
	"typenext/internal/core"
	"unsafe"
)

var (
	pEnumWindows       = user32.NewProc("EnumWindows")
	pIsWindowVisible   = user32.NewProc("IsWindowVisible")
	pGetWindowRect     = user32.NewProc("GetWindowRect")
	pDwmGetAttribute   = dwmapi.NewProc("DwmGetWindowAttribute")
	enumeratedWindows  []uintptr // UI thread only.
	enumWindowCallback = syscall.NewCallback(func(w, _ uintptr) uintptr {
		enumeratedWindows = append(enumeratedWindows, w)
		return 1
	})
)

type runningApp struct{ process, title string }

// runningApps lists applications with an ordinary visible window. It uses the
// same process lookup as approval, so a listed name is the name being checked.
func runningApps() []runningApp {
	enumeratedWindows = nil
	pEnumWindows.Call(enumWindowCallback, 0)
	var apps []runningApp
	for _, w := range enumeratedWindows {
		if visible, _, _ := pIsWindowVisible.Call(w); visible == 0 {
			continue
		}
		owner, _, _ := pGetWindow.Call(w, 4) // GW_OWNER
		extended, _, _ := pGetWindowLongPtr.Call(w, windowExtendedStyle)
		var cloaked uint32 // Suspended Store apps keep windows that nobody can see.
		pDwmGetAttribute.Call(w, 14, uintptr(unsafe.Pointer(&cloaked)), 4)
		if owner != 0 || extended&0x80 != 0 || cloaked != 0 { // WS_EX_TOOLWINDOW
			continue
		}
		title := windowText(w)
		pid, process, err := processOf(w)
		if title == "" || err != nil || pid == uint32(os.Getpid()) {
			continue
		}
		apps = append(apps, runningApp{strings.ToLower(process), title})
	}
	enumeratedWindows = nil
	return apps
}

// addableApps keeps one entry per process that approval would newly allow.
func addableApps(running []runningApp, listed []string) []runningApp {
	seen := map[string]bool{
		// Many Store apps share this host. Approving it for one would approve all of them.
		"applicationframehost.exe": true,
	}
	for _, name := range listed {
		seen[strings.ToLower(name)] = true
	}
	var choices []runningApp
	for _, app := range running {
		approved := core.Config{AllowedApps: []string{app.process}}
		if seen[app.process] || !strings.HasSuffix(app.process, ".exe") || !approved.Allows(app.process) { // Built-in blocklist.
			continue
		}
		seen[app.process] = true
		choices = append(choices, app)
	}
	sort.Slice(choices, func(i, j int) bool { return choices[i].process < choices[j].process })
	return choices
}

func (app runningApp) menuText() string {
	title := strings.Join(strings.Fields(app.title), " ") // A tab would start a shortcut column.
	if short := core.Head(title, 50); short != title {
		title = short + "…"
	}
	return strings.ReplaceAll(app.process+" — "+title, "&", "&&")
}

func (a *app) chooseRunningApp() {
	choices := addableApps(runningApps(), parseAllowedApps(windowText(a.controls[ctrlAllowed])))
	menu, _, _ := pCreatePopupMenu.Call()
	defer pDestroyMenu.Call(menu)
	for i, choice := range choices {
		pAppendMenu.Call(menu, 0, uintptr(i+1), uintptr(unsafe.Pointer(u16(choice.menuText()))))
	}
	if len(choices) == 0 {
		pAppendMenu.Call(menu, 1, 0, uintptr(unsafe.Pointer(u16("No other running apps to add")))) // MF_GRAYED
	}
	var button rect
	pGetWindowRect.Call(a.controls[idAddApp], uintptr(unsafe.Pointer(&button)))
	choice, _, _ := pTrackPopupMenu.Call(menu, 0x100|8, uintptr(int64(button.Right)), uintptr(int64(button.Bottom)), 0, a.window, 0) // RETURNCMD | RIGHTALIGN
	if choice > 0 && int(choice) <= len(choices) {
		a.addAllowedApp(choices[choice-1].process)
	}
}

// addAllowedApp edits only the list. Approval still requires Save settings.
func (a *app) addAllowedApp(process string) {
	list := a.controls[ctrlAllowed]
	line := process
	if text := windowText(list); text != "" && !strings.HasSuffix(text, "\n") {
		line = "\r\n" + process
	}
	end, _, _ := pGetWindowTextLength.Call(list)
	pSendMessage.Call(list, 0xb1, end, end)                              // EM_SETSEL
	pSendMessage.Call(list, 0xc2, 1, uintptr(unsafe.Pointer(u16(line)))) // EM_REPLACESEL, undoable
	pSendMessage.Call(list, 0xb7, 0, 0)                                  // EM_SCROLLCARET
	a.refreshPending()
	a.setStatus("Added " + process + " to the list. Click Save settings to approve it.")
}
