//go:build windows && amd64

package win

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	shcore                    = syscall.NewLazyDLL("shcore.dll")
	pGetDpiForMonitor         = shcore.NewProc("GetDpiForMonitor")
	pGetDpiForWindow          = user32.NewProc("GetDpiForWindow")
	pAdjustWindowRectEx       = user32.NewProc("AdjustWindowRectEx")
	pAdjustWindowRectExForDpi = user32.NewProc("AdjustWindowRectExForDpi")
	pGetWindowDpiContext      = user32.NewProc("GetWindowDpiAwarenessContext")
	pSetThreadDpiContext      = user32.NewProc("SetThreadDpiAwarenessContext")
	pLogicalToPhysicalPoint   = user32.NewProc("LogicalToPhysicalPointForPerMonitorDPI")
)

// The manifest makes TypeNext per-monitor DPI aware, so every window has its
// own scale. Layout code uses unscaled pixels and keeps them for later changes.
type windowLayout struct {
	scale        float64
	clientHeight int // Fixed-size settings windows only.
}

type placement struct {
	x, y, w, h int
	font       fontRole
}

type fontRole int

const (
	bodyFont fontRole = iota
	boldFont
	headingFont
	smallFont
)

type fontKey struct {
	role  fontRole
	scale float64
}

func (a *app) font(role fontRole, scale float64) uintptr {
	key := fontKey{role, scale}
	if font := a.fonts[key]; font != 0 {
		return font
	}
	if a.fonts == nil {
		a.fonts = map[fontKey]uintptr{}
	}
	spec := [...]struct{ size, weight int }{bodyFont: {16, 400}, boldFont: {16, 700}, headingFont: {25, 600}, smallFont: {13, 400}}[role]
	font, _, _ := pCreateFont.Call(uintptr(int64(-scaled(spec.size, scale))), 0, 0, 0, uintptr(spec.weight), 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(u16("Segoe UI"))))
	a.fonts[key] = font
	return font
}

func scaled(v int, scale float64) int { return int(float64(v) * scale) }

// s uses the system scale; windows on another monitor use scaleOf instead.
func (a *app) s(v int) int { return scaled(v, a.scale) }

func (a *app) scaleOf(w uintptr) float64 {
	if layout := a.layouts[w]; layout != nil {
		return layout.scale
	}
	return a.scale
}

// trackWindow records the DPI of the monitor on which Windows placed a window.
func (a *app) trackWindow(w uintptr, clientHeight int) *windowLayout {
	layout := &windowLayout{scale: a.scale, clientHeight: clientHeight}
	if pGetDpiForWindow.Find() == nil {
		if dpi, _, _ := pGetDpiForWindow.Call(w); dpi >= 96 {
			layout.scale = float64(dpi) / 96
		}
	}
	if a.layouts == nil {
		a.layouts = map[uintptr]*windowLayout{}
	}
	a.layouts[w] = layout
	return layout
}

// Call before destroying a window, because Windows can reuse its handles.
func (a *app) forgetWindow(w uintptr) {
	for _, child := range childWindows(w) {
		delete(a.placements, child)
	}
	delete(a.layouts, w)
}

func (a *app) place(control uintptr, p placement) {
	if a.placements == nil {
		a.placements = map[uintptr]placement{}
	}
	a.placements[control] = p
}

func (a *app) setFont(control uintptr, role fontRole) {
	p := a.placements[control]
	p.font = role
	a.place(control, p)
	parent, _, _ := pGetParent.Call(control)
	pSendMessage.Call(control, 0x30, a.font(role, a.scaleOf(parent)), 1)
}

// All framed windows share a client width. Windows supplies the caption and border sizes.
func framedWindowBounds(style, extended uintptr, clientHeight int, scale float64) (rect, error) {
	bounds := rect{Right: int32(scaled(settingsClientWidth, scale)), Bottom: int32(scaled(clientHeight, scale))}
	var ok uintptr
	var err error
	if pAdjustWindowRectExForDpi.Find() == nil {
		ok, _, err = pAdjustWindowRectExForDpi.Call(uintptr(unsafe.Pointer(&bounds)), style, 0, extended, uintptr(scale*96+0.5))
	} else {
		ok, _, err = pAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&bounds)), style, 0, extended)
	}
	if ok == 0 {
		return rect{}, fmt.Errorf("size window: %v", err)
	}
	return bounds, nil
}

// scaledWindowSize gives Windows the exact size of a fixed layout at a new DPI.
// Without it, linear scaling of the frame leaves the client area a little off.
func (a *app) scaledWindowSize(w uintptr, dpi uint32, size *struct{ W, H int32 }) bool {
	layout := a.layouts[w]
	if layout == nil || layout.clientHeight == 0 {
		return false
	}
	bounds, err := framedWindowBounds(settingsStyle, settingsExtendedStyle, layout.clientHeight, float64(dpi)/96)
	if err != nil {
		return false
	}
	size.W, size.H = bounds.Right-bounds.Left, bounds.Bottom-bounds.Top
	return true
}

// changeDPI applies the scale and bounds suggested when a window changes monitor.
func (a *app) changeDPI(w uintptr, dpi uint32, suggested rect) {
	layout := a.layouts[w]
	if layout == nil || w == a.overlay || dpi < 96 {
		return // showOverlay chooses the preview's scale and bounds itself.
	}
	layout.scale = float64(dpi) / 96
	pSetWindowPos.Call(w, 0, uintptr(int64(suggested.Left)), uintptr(int64(suggested.Top)), uintptr(suggested.Right-suggested.Left), uintptr(suggested.Bottom-suggested.Top), 0x14) // NOZORDER | NOACTIVATE
	for _, child := range childWindows(w) {
		if p, ok := a.placements[child]; ok {
			pSendMessage.Call(child, 0x30, a.font(p.font, layout.scale), 0)
			pMoveWindow.Call(child, uintptr(scaled(p.x, layout.scale)), uintptr(scaled(p.y, layout.scale)), uintptr(scaled(p.w, layout.scale)), uintptr(max(1, scaled(p.h, layout.scale))), 0)
		}
	}
	if w == a.pad && a.padEdit != 0 {
		pSendMessage.Call(a.padEdit, 0x30, a.font(bodyFont, layout.scale), 0)
		a.colorPad(a.padEdit)
		resizePadEdit(w, a.padEdit, scaled(10, layout.scale))
	}
	pRedrawWindow.Call(w, 0, 0, 0x85) // INVALIDATE | ERASE | ALLCHILDREN
}

func (a *app) monitorScale(monitor uintptr) float64 {
	if pGetDpiForMonitor.Find() == nil {
		var x, y uint32
		if hr, _, _ := pGetDpiForMonitor.Call(monitor, 0, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y))); hr == 0 && x >= 96 { // MDT_EFFECTIVE_DPI
			return float64(x) / 96
		}
	}
	return a.scale
}

// physicalCaret converts a caret rectangle to physical screen coordinates.
// GetGUIThreadInfo reports it in the DPI space of the application that owns the
// caret, which differs from TypeNext's when Windows scales that application.
func physicalCaret(caret uintptr, r rect) (top, bottom point, ok bool) {
	top, bottom = point{r.Left, r.Top}, point{r.Left, r.Bottom}
	convert := pGetWindowDpiContext.Find() == nil && pSetThreadDpiContext.Find() == nil && pLogicalToPhysicalPoint.Find() == nil
	if convert {
		// The awareness context belongs to the OS thread.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		context, _, _ := pGetWindowDpiContext.Call(caret)
		previous, _, _ := pSetThreadDpiContext.Call(context)
		convert = previous != 0
		if convert {
			defer pSetThreadDpiContext.Call(previous)
		}
	}
	for _, p := range []*point{&top, &bottom} {
		if ok, _, _ := pClientToScreen.Call(caret, uintptr(unsafe.Pointer(p))); ok == 0 {
			return point{}, point{}, false
		}
		if convert {
			pLogicalToPhysicalPoint.Call(caret, uintptr(unsafe.Pointer(p)))
		}
	}
	return top, bottom, true
}
