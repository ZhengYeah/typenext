//go:build windows && amd64

package win

type severity int

const (
	levelInfo severity = iota
	levelWarning
	levelError
)

// Control tags are stored in GWLP_USERDATA. They use the upper half of the
// value because window handles fit in the lower half: a padding strip stores
// the handle of its status label and always shows that label's severity.
const (
	statusSurfaceTag = 0x544E5354 << 32
	separatorTag     = 0x544E5345 << 32
)

func controlTag(control uintptr) uintptr {
	tag, _, _ := pGetWindowLongPtr.Call(control, windowUserData)
	return tag
}

func statusSeverity(control uintptr) (severity, bool) {
	tag := controlTag(control)
	if tag != 0 && tag>>32 == 0 {
		tag = controlTag(tag)
	}
	if level := severity(tag & 0xf); tag&^0xf == statusSurfaceTag && level <= levelError {
		return level, true
	}
	return levelInfo, false
}

// Keep native accessible static text while giving each status surface padding.
// The marker belongs to the HWND, so destroying a dialog cannot leave
// stale handle entries that accidentally color controls in a later dialog.
func (a *app) statusText(parent uintptr, text string, id, x, y, w, h int) uintptr {
	const px, py = statusPaddingX, statusPaddingY
	label := a.controlIn(parent, "STATIC", text, id, x+px, y+py, w-2*px, h-2*py, 0x80) // SS_NOPREFIX
	pSetWindowLongPtr.Call(label, windowUserData, statusSurfaceTag)
	a.setFont(label, smallFont)
	// Padding strips do not overlap the text HWND.
	// Overlapping static siblings can repaint over one another during native window redraw/capture.
	for _, edge := range [][4]int{{x, y, w, py}, {x, y + h - py, w, py}, {x, y + py, px, h - 2*py}, {x + w - px, y + py, px, h - 2*py}} {
		strip := a.controlIn(parent, "STATIC", "", 0, edge[0], edge[1], edge[2], edge[3], 0)
		pSetWindowLongPtr.Call(strip, windowUserData, label)
	}
	return label
}

func (a *app) showStatus(label uintptr, level severity, text string) {
	if label == 0 {
		return
	}
	if current, _ := statusSeverity(label); current != level {
		pSetWindowLongPtr.Call(label, windowUserData, statusSurfaceTag|uintptr(level))
		parent, _, _ := pGetParent.Call(label)
		for _, sibling := range childWindows(parent) {
			if sibling == label || controlTag(sibling) == label {
				pInvalidateRect.Call(sibling, 0, 1)
			}
		}
	}
	setControlText(label, text)
}

func (a *app) setStatus(s string)                      { a.setStatusLevel(levelInfo, s) }
func (a *app) setWarning(s string)                     { a.setStatusLevel(levelWarning, s) }
func (a *app) setError(s string)                       { a.setStatusLevel(levelError, s) }
func (a *app) setStatusLevel(level severity, s string) { a.showStatus(a.statusLabel, level, s) }
