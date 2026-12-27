//go:build windows && amd64

package win

import (
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"typenext/internal/core"
	"unsafe"
)

var layoutTestScales = []float64{1, 1.25, 1.5, 1.75, 2, 2.5, 3}

func newLayoutTestApp(t *testing.T, scale float64) *app {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	inst, _, _ := pGetModuleHandle.Call(0)
	parent, _, err := pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), 0, 0x00cf0000, 0, 0, 800, 850, 0, 0, inst, 0)
	if parent == 0 {
		t.Fatalf("create hidden settings parent: %v", err)
	}
	t.Cleanup(func() { pDestroyWindow.Call(parent) })
	a := &app{window: parent, instance: inst, cfg: core.DefaultConfig(), controls: map[int]uintptr{}, scale: scale, enabled: true}
	a.font, a.boldFont = a.makeFont(16, 400), a.makeFont(16, 700)
	a.heading, a.smallFont = a.makeFont(25, 600), a.makeFont(13, 400)
	t.Cleanup(func() {
		for _, font := range []uintptr{a.font, a.boldFont, a.heading, a.smallFont} {
			pDeleteObject.Call(font)
		}
	})
	return a
}

func TestMainSettingsTextIsNotClipped(t *testing.T) {
	for _, scale := range layoutTestScales {
		t.Run(fmt.Sprint(scale), func(t *testing.T) {
			a := newLayoutTestApp(t, scale)
			a.buildSettings()
			// Connection and result messages can wrap to a second line.
			setControlText(a.connectionLabel, "First line\r\nSecond line")
			setControlText(a.statusLabel, "First line\r\nSecond line")
			setControlText(a.shortcutLabel, "Suggest: Ctrl+Space")
			getWindow := user32.NewProc("GetWindow")
			className := user32.NewProc("GetClassNameW")
			checkedLabels := 0
			for w, _, _ := getWindow.Call(a.window, 5); w != 0; w, _, _ = getWindow.Call(w, 2) { // GW_CHILD, GW_HWNDNEXT
				var class [16]uint16
				className.Call(w, uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
				text := windowText(w)
				if syscall.UTF16ToString(class[:]) != "Static" || text == "" {
					continue
				}
				checkedLabels++
				var box rect
				pGetClientRect.Call(w, uintptr(unsafe.Pointer(&box)))
				font, _, _ := pSendMessage.Call(w, 0x31, 0, 0) // WM_GETFONT
				dc, _, _ := pGetDC.Call(w)
				old, _, _ := pSelectObject.Call(dc, font)
				need := rect{Right: box.Right}
				pDrawText.Call(dc, uintptr(unsafe.Pointer(u16(text))), ^uintptr(0), uintptr(unsafe.Pointer(&need)), 0x400|0x10)
				pSelectObject.Call(dc, old)
				pReleaseDC.Call(w, dc)
				if need.Bottom > box.Bottom {
					t.Errorf("%q needs %d pixels but its label has %d", text, need.Bottom, box.Bottom)
				}
			}
			if checkedLabels < 10 {
				t.Fatalf("checked only %d labels", checkedLabels)
			}
		})
	}
}

func TestPreviewWidthFitsContent(t *testing.T) {
	const footer = "Tab or Ctrl+Shift+F10 to insert · Esc to dismiss"
	long := strings.Repeat("a longer continuation ", 12)
	for _, scale := range layoutTestScales {
		t.Run(fmt.Sprint(scale), func(t *testing.T) {
			a := newLayoutTestApp(t, scale)
			limit := a.s(560)
			short, height := a.overlaySize("qwen3:4b", "is strong.", footer)
			if short >= limit*3/4 || height != a.s(80) {
				t.Fatalf("short preview = %dx%d, limit %d", short, height, limit)
			}
			wide, tall := a.overlaySize("qwen3:4b", long, footer)
			if wide <= short || wide > limit || tall <= height {
				t.Fatalf("long preview = %dx%d, short %dx%d, limit %d", wide, tall, short, height, limit)
			}
			if named, _ := a.overlaySize(strings.Repeat("model", 40), "is strong.", footer); named > limit {
				t.Fatalf("long model name widened the preview to %d, limit %d", named, limit)
			}
			// Streaming updates must not shrink a visible preview.
			a.overlayWidth = wide
			if width, _ := a.overlaySize("qwen3:4b", "is strong.", footer); width != wide {
				t.Fatalf("visible preview shrank from %d to %d", wide, width)
			}
			a.hideOverlay()
			if width, _ := a.overlaySize("qwen3:4b", "is strong.", footer); width != short {
				t.Fatalf("a new preview kept the old width: %d, want %d", width, short)
			}
		})
	}
}
