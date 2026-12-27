//go:build windows && amd64

package win

import (
	"fmt"
	"unsafe"
)

const (
	settingsClientWidth   = 752
	settingsStyle         = 0x00CA0000
	settingsExtendedStyle = 0x00010000
	windowStyle           = ^uintptr(15) // GWL_STYLE (-16)
	windowExtendedStyle   = ^uintptr(19) // GWL_EXSTYLE (-20)
	windowUserData        = ^uintptr(20) // GWLP_USERDATA (-21)
	// Two small-font lines need 36 of a 44-pixel status surface.
	statusPaddingX, statusPaddingY = 8, 4
)

var (
	pSetWindowLongPtr = user32.NewProc("SetWindowLongPtrW")
	pGetWindowLongPtr = user32.NewProc("GetWindowLongPtrW")
)

func (a *app) createSettingsWindow(title string, x, y, clientHeight int, owner uintptr) (uintptr, error) {
	bounds, err := framedWindowBounds(settingsStyle, settingsExtendedStyle, clientHeight, a.scale)
	if err != nil {
		return 0, err
	}
	w, _, err := pCreateWindowEx.Call(settingsExtendedStyle, uintptr(unsafe.Pointer(u16("TypeNextWindow"))), uintptr(unsafe.Pointer(u16(title))), settingsStyle,
		uintptr(x), uintptr(y), uintptr(bounds.Right-bounds.Left), uintptr(bounds.Bottom-bounds.Top), owner, 0, a.instance, 0)
	if w == 0 {
		return 0, fmt.Errorf("create settings window: %v", err)
	}
	// The monitor is known only now. Its scale can differ from the system scale.
	if layout := a.trackWindow(w, clientHeight); layout.scale != a.scale {
		if bounds, err := framedWindowBounds(settingsStyle, settingsExtendedStyle, clientHeight, layout.scale); err == nil {
			pSetWindowPos.Call(w, 0, 0, 0, uintptr(bounds.Right-bounds.Left), uintptr(bounds.Bottom-bounds.Top), 0x16) // NOMOVE | NOZORDER | NOACTIVATE
		}
	}
	a.themeWindow(w)
	return w, nil
}

func enableControl(control uintptr, enabled bool) {
	value := uintptr(0)
	if enabled {
		value = 1
	}
	pEnableWindow.Call(control, value)
}

func (a *app) separatorIn(parent uintptr, x, y, w int) {
	line := a.controlIn(parent, "STATIC", "", 0, x, y, w, 1, 0)
	pSetWindowLongPtr.Call(line, windowUserData, separatorTag)
}

func (a *app) sectionLabel(parent uintptr, text string, x, y, w, h int) {
	a.setFont(a.controlIn(parent, "STATIC", text, 0, x, y, w, h, 0), boldFont)
}
