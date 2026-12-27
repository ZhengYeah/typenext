//go:build windows && amd64

package win

import (
	"testing"
	"unsafe"
)

func windowBounds(t *testing.T, w uintptr) rect {
	t.Helper()
	var r rect
	if ok, _, err := pGetWindowRect.Call(w, uintptr(unsafe.Pointer(&r))); ok == 0 {
		t.Fatalf("get window bounds: %v", err)
	}
	return r
}

// Moving a window to another monitor must give the layout that it would have
// had if it had been created there, and moving it back must restore it.
func TestDPIChangeMatchesFreshLayout(t *testing.T) {
	// Windows limits a framed window to the desktop size, and CI has only 1024x768.
	const suggestedWidth, suggestedHeight = 640, 480
	moved := newLayoutTestApp(t, 1)
	moved.trackWindow(moved.window, 732).scale = 1
	moved.buildSettings()
	offsets := func(a *app) []rect {
		parent := windowBounds(t, a.window)
		var all []rect
		for _, child := range childWindows(a.window) {
			r := windowBounds(t, child)
			all = append(all, rect{r.Left - parent.Left, r.Top - parent.Top, r.Right - r.Left, r.Bottom - r.Top})
		}
		return all
	}
	original := offsets(moved)
	for _, scale := range []float64{1.5, 2, 1.25, 1} {
		moved.changeDPI(moved.window, uint32(scale*96), rect{10, 20, 10 + suggestedWidth, 20 + suggestedHeight})
		if r := windowBounds(t, moved.window); r != (rect{10, 20, 10 + suggestedWidth, 20 + suggestedHeight}) {
			t.Fatalf("scale %v ignored the suggested bounds: %+v", scale, r)
		}
		fresh := newLayoutTestApp(t, scale)
		fresh.buildSettings()
		got, want := offsets(moved), offsets(fresh)
		if len(got) != len(want) || len(got) < 30 {
			t.Fatalf("scale %v has %d controls, want %d", scale, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("scale %v control %d = %+v, want %+v", scale, i, got[i], want[i])
			}
		}
		font, _, _ := pSendMessage.Call(moved.statusLabel, 0x31, 0, 0) // WM_GETFONT
		if font != moved.font(smallFont, scale) {
			t.Errorf("scale %v kept the old status font", scale)
		}
	}
	for i, r := range offsets(moved) {
		if r != original[i] {
			t.Errorf("returning to 100%% moved control %d from %+v to %+v", i, original[i], r)
		}
	}
	moved.forgetWindow(moved.window)
	if len(moved.placements) != 0 || len(moved.layouts) != 0 {
		t.Fatalf("a closed window left %d placements and %d layouts", len(moved.placements), len(moved.layouts))
	}
}

func TestFixedWindowRequestsExactClientSize(t *testing.T) {
	a := newLayoutTestApp(t, 1)
	a.trackWindow(a.window, 732)
	for _, dpi := range []uint32{96, 120, 144, 192} {
		var size struct{ W, H int32 }
		if !a.scaledWindowSize(a.window, dpi, &size) {
			t.Fatalf("no size for DPI %d", dpi)
		}
		// Subtract the frame that Windows adds at this DPI.
		var frame rect
		if ok, _, err := pAdjustWindowRectExForDpi.Call(uintptr(unsafe.Pointer(&frame)), settingsStyle, 0, settingsExtendedStyle, uintptr(dpi)); ok == 0 {
			t.Fatal(err)
		}
		scale := float64(dpi) / 96
		if w, h := size.W-(frame.Right-frame.Left), size.H-(frame.Bottom-frame.Top); int(w) != scaled(settingsClientWidth, scale) || int(h) != scaled(732, scale) {
			t.Errorf("DPI %d client = %dx%d", dpi, w, h)
		}
	}
	a.trackWindow(a.window, 0)
	if a.scaledWindowSize(a.window, 144, &struct{ W, H int32 }{}) {
		t.Fatal("a resizable window must use the default scaling")
	}
}

func TestPhysicalCaretMatchesUnscaledWindow(t *testing.T) {
	a := newLayoutTestApp(t, 1)
	edit := a.control("EDIT", "text", 900, 40, 60, 200, 28, 0)
	caret := rect{7, 3, 8, 21}
	top, bottom, ok := physicalCaret(edit, caret)
	want := point{caret.Left, caret.Bottom}
	pClientToScreen.Call(edit, uintptr(unsafe.Pointer(&want)))
	if !ok || bottom != want || bottom.Y-top.Y != caret.Bottom-caret.Top {
		t.Fatalf("caret = %+v to %+v, ok %v; want bottom %+v", top, bottom, ok, want)
	}
	if _, _, ok := physicalCaret(0, caret); ok {
		t.Fatal("a missing caret window must fail")
	}
}
