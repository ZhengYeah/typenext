//go:build windows && amd64

package win

import (
	"syscall"
	"unsafe"
)

var (
	uxtheme              = syscall.NewLazyDLL("uxtheme.dll")
	dwmapi               = syscall.NewLazyDLL("dwmapi.dll")
	pSetWindowTheme      = uxtheme.NewProc("SetWindowTheme")
	pOpenThemeData       = uxtheme.NewProc("OpenThemeData")
	pCloseThemeData      = uxtheme.NewProc("CloseThemeData")
	pDrawThemeBackground = uxtheme.NewProc("DrawThemeBackground")
	pGetThemePartSize    = uxtheme.NewProc("GetThemePartSize")
	pDwmSetAttribute     = dwmapi.NewProc("DwmSetWindowAttribute")
	pGetSysColor         = user32.NewProc("GetSysColor")
	pSystemParameters    = user32.NewProc("SystemParametersInfoW")
	pRedrawWindow        = user32.NewProc("RedrawWindow")
	pDrawFocusRect       = user32.NewProc("DrawFocusRect")
	pGetClassName        = user32.NewProc("GetClassNameW")
	pGetWindow           = user32.NewProc("GetWindow")
	pGetComboBoxInfo     = user32.NewProc("GetComboBoxInfo")
)

// surface pairs a background with the text drawn on it, so neither can be
// changed for one theme while the other keeps a color from another theme.
type surface struct{ background, text uintptr }

type palette struct {
	dark, contrast                            bool
	window, field                             surface
	status                                    [3]surface // indexed by severity
	separator                                 uintptr
	overlay, overlayFooter                    surface
	overlayKey, overlayAccept                 surface // keycaps; overlayAccept marks the main key that inserts text
	overlayBorder, overlayMuted, overlayError uintptr
}

// rgb converts 0xRRGGBB to the 0xBBGGRR byte order of a GDI COLORREF.
func rgb(v uint32) uintptr { return uintptr(v&0xff<<16 | v&0xff00 | v>>16&0xff) }

var lightPalette = palette{
	window:    surface{rgb(0xF6F8FA), rgb(0x000000)},
	field:     surface{rgb(0xFFFFFF), rgb(0x000000)},
	separator: rgb(0xC5CAD0),
	status: [3]surface{
		levelInfo:    {rgb(0xE6E9EC), rgb(0x4C5562)},
		levelWarning: {rgb(0xFFF0C2), rgb(0x5C4300)},
		levelError:   {rgb(0xFCE0E2), rgb(0x8A1218)},
	},
	overlay:       surface{rgb(0xFFFFFF), rgb(0x1B1F24)},
	overlayFooter: surface{rgb(0xF6F8FA), rgb(0x57606A)},
	overlayKey:    surface{rgb(0xFFFFFF), rgb(0x3D4650)},
	overlayAccept: surface{rgb(0x1F5FD0), rgb(0xFFFFFF)},
	overlayBorder: rgb(0xC5CAD0), overlayMuted: rgb(0x57606A), overlayError: rgb(0xB3261E),
}

var darkPalette = palette{
	dark:      true,
	window:    surface{rgb(0x202327), rgb(0xF2F4F7)},
	field:     surface{rgb(0x2B2F34), rgb(0xF2F4F7)},
	separator: rgb(0x454B53),
	status: [3]surface{
		levelInfo:    {rgb(0x2D3238), rgb(0xC5CCD5)},
		levelWarning: {rgb(0x453818), rgb(0xFBE3A3)},
		levelError:   {rgb(0x4D2427), rgb(0xFFCACD)},
	},
	overlay:       surface{rgb(0x2B2F34), rgb(0xF2F4F7)},
	overlayFooter: surface{rgb(0x24272C), rgb(0xB4BCC6)},
	overlayKey:    surface{rgb(0x363B42), rgb(0xDDE2E8)},
	overlayAccept: surface{rgb(0x7DB4FF), rgb(0x0B1B33)},
	overlayBorder: rgb(0x50575F), overlayMuted: rgb(0xB4BCC6), overlayError: rgb(0xFFA8A3),
}

// contrastPalette uses only the colors chosen in the user's contrast theme.
func contrastPalette(systemColor func(int) uintptr) palette {
	normal := surface{systemColor(5), systemColor(8)}        // COLOR_WINDOW, COLOR_WINDOWTEXT
	highlighted := surface{systemColor(13), systemColor(14)} // COLOR_HIGHLIGHT, COLOR_HIGHLIGHTTEXT
	return palette{
		contrast: true,
		window:   normal, field: normal,
		status:    [3]surface{levelInfo: normal, levelWarning: highlighted, levelError: highlighted},
		separator: normal.text,
		overlay:   normal, overlayFooter: normal, overlayKey: normal, overlayAccept: highlighted,
		overlayBorder: normal.text, overlayMuted: normal.text, overlayError: normal.text,
	}
}

func systemPalette() palette {
	if highContrastEnabled() {
		return contrastPalette(func(index int) uintptr {
			color, _, _ := pGetSysColor.Call(uintptr(index))
			return color
		})
	}
	if darkAppsEnabled() {
		return darkPalette
	}
	return lightPalette
}

func highContrastEnabled() bool {
	info := struct {
		Size, Flags uint32
		Scheme      uintptr
	}{}
	info.Size = uint32(unsafe.Sizeof(info))
	ok, _, _ := pSystemParameters.Call(0x42, uintptr(info.Size), uintptr(unsafe.Pointer(&info)), 0) // SPI_GETHIGHCONTRAST
	return ok != 0 && info.Flags&1 != 0
}

// Windows exposes the "app mode" choice through this per-user value.
// A missing value means the light default.
func darkAppsEnabled() bool {
	var key syscall.Handle
	path := u16(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`)
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, path, 0, syscall.KEY_READ, &key) != nil {
		return false
	}
	defer syscall.RegCloseKey(key)
	var kind, light uint32
	size := uint32(unsafe.Sizeof(light))
	err := syscall.RegQueryValueEx(key, u16("AppsUseLightTheme"), nil, &kind, (*byte)(unsafe.Pointer(&light)), &size)
	return err == nil && kind == syscall.REG_DWORD && light == 0
}

// solidBrush caches the few palette colors until releaseDrawing.
func (a *app) solidBrush(color uintptr) uintptr {
	if brush := a.brushes[color]; brush != 0 {
		return brush
	}
	if a.brushes == nil {
		a.brushes = map[uintptr]uintptr{}
	}
	brush, _, _ := pCreateSolidBrush.Call(color)
	a.brushes[color] = brush
	return brush
}

func (a *app) releaseDrawing() {
	for _, brush := range a.brushes {
		pDeleteObject.Call(brush)
	}
	for _, font := range a.fonts {
		pDeleteObject.Call(font)
	}
	a.brushes, a.fonts = nil, nil
}

func (a *app) eraseBackground(w, dc uintptr) {
	var client rect
	pGetClientRect.Call(w, uintptr(unsafe.Pointer(&client)))
	pFillRect.Call(dc, uintptr(unsafe.Pointer(&client)), a.solidBrush(a.theme.window.background))
}

// controlColors answers the WM_CTLCOLOR messages of labels, checkboxes, and fields.
func (a *app) controlColors(message uint32, dc, control uintptr) (uintptr, bool) {
	colors, mode := a.theme.window, uintptr(1) // TRANSPARENT
	switch message {
	case 0x133, 0x134: // WM_CTLCOLOREDIT, WM_CTLCOLORLISTBOX
		if !a.theme.dark {
			return 0, false // Light and contrast themes already color fields correctly.
		}
		colors = a.theme.field
	default:
		if controlTag(control) == separatorTag {
			return a.solidBrush(a.theme.separator), true
		}
		if level, ok := statusSeverity(control); ok {
			colors, mode = a.theme.status[level], 2 // OPAQUE: repaint changing status text cleanly.
		}
	}
	pSetBkColor.Call(dc, colors.background)
	pSetTextColor.Call(dc, colors.text)
	pSetBkMode.Call(dc, mode)
	// Return a solid brush so changing text also clears its previous contents.
	return a.solidBrush(colors.background), true
}

func className(w uintptr) string {
	var name [32]uint16
	pGetClassName.Call(w, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	return syscall.UTF16ToString(name[:])
}

func childWindows(parent uintptr) []uintptr {
	var children []uintptr
	for w, _, _ := pGetWindow.Call(parent, 5); w != 0; w, _, _ = pGetWindow.Call(w, 2) { // GW_CHILD, GW_HWNDNEXT
		children = append(children, w)
	}
	return children
}

// themeControl selects the dark variant that Windows ships for a control class.
// An unavailable variant leaves the normal light control, which stays readable.
func (a *app) themeControl(control uintptr) {
	set := func(w uintptr, dark string) {
		name := uintptr(0)
		if a.theme.dark {
			name = uintptr(unsafe.Pointer(u16(dark)))
		}
		pSetWindowTheme.Call(w, name, 0)
	}
	switch className(control) {
	case "Button":
		set(control, "DarkMode_Explorer")
	case "Edit":
		if style, _, _ := pGetWindowLongPtr.Call(control, windowStyle); style&0x200000 != 0 { // WS_VSCROLL
			set(control, "DarkMode_Explorer")
			a.flattenEdge(control)
		} else {
			set(control, "DarkMode_CFD")
		}
	case "ComboBox":
		set(control, "DarkMode_CFD")
		info := struct {
			Size              uint32
			Item, Button      rect
			State             uint32
			Combo, Edit, List uintptr
		}{}
		info.Size = uint32(unsafe.Sizeof(info))
		if ok, _, _ := pGetComboBoxInfo.Call(control, uintptr(unsafe.Pointer(&info))); ok != 0 {
			set(info.List, "DarkMode_Explorer")
		}
	case "RICHEDIT50W":
		set(control, "DarkMode_Explorer")
		a.flattenEdge(control)
		a.colorPad(control)
	}
}

// The variant with dark scroll bars has no dark border, so Windows would draw
// a white classic edge. The field color alone marks the area in the dark theme.
func (a *app) flattenEdge(control uintptr) {
	const clientEdge = 0x200
	style, _, _ := pGetWindowLongPtr.Call(control, windowExtendedStyle)
	wanted := style | clientEdge
	if a.theme.dark {
		wanted = style &^ clientEdge
	}
	if wanted != style {
		pSetWindowLongPtr.Call(control, windowExtendedStyle, wanted)
		pSetWindowPos.Call(control, 0, 0, 0, 0, 0, 0x37) // NOSIZE | NOMOVE | NOZORDER | NOACTIVATE | FRAMECHANGED
	}
}

// Rich Edit ignores WM_CTLCOLOR, so the test pad's colors are set directly.
func (a *app) colorPad(edit uintptr) {
	format := struct {
		Size, Mask, Effects uint32
		Height, Offset      int32
		Color               uint32
		CharSet, Pitch      byte
		Face                [32]uint16
	}{Mask: 0x40000000, Effects: 0x40000000} // CFM_COLOR, CFE_AUTOCOLOR
	format.Size = uint32(unsafe.Sizeof(format))
	useSystem := uintptr(1)
	if a.theme.dark {
		useSystem = 0
		format.Effects = 0
		format.Color = uint32(a.theme.field.text)
	}
	pSendMessage.Call(edit, 0x400+67, useSystem, a.theme.field.background) // EM_SETBKGNDCOLOR
	pSendMessage.Call(edit, 0x400+68, 4, uintptr(unsafe.Pointer(&format))) // EM_SETCHARFORMAT, SCF_ALL
}

func (a *app) themeWindow(w uintptr) {
	dark := uint32(0)
	if a.theme.dark {
		dark = 1
	}
	pDwmSetAttribute.Call(w, 20, uintptr(unsafe.Pointer(&dark)), 4) // DWMWA_USE_IMMERSIVE_DARK_MODE
}

// refreshTheme follows theme changes while TypeNext is running.
func (a *app) refreshTheme() {
	theme := systemPalette()
	if theme == a.theme {
		return
	}
	a.theme = theme
	for _, w := range []uintptr{a.window, a.apiWindow, a.hotkeyWindow, a.pad} {
		if w == 0 {
			continue
		}
		a.themeWindow(w)
		for _, child := range childWindows(w) {
			a.themeControl(child)
		}
		pRedrawWindow.Call(w, 0, 0, 0x485) // INVALIDATE | ERASE | ALLCHILDREN | FRAME
	}
	if a.overlay != 0 {
		a.frameOverlay()
		pInvalidateRect.Call(a.overlay, 0, 1)
	}
}

type customDraw struct {
	Control, ID uintptr
	Code        uint32
	_           uint32 // NMHDR ends on an 8-byte boundary on Windows x64.
	Stage       uint32
	DC          uintptr
	Bounds      rect
	Item        uintptr
	State       uint32
	Param       uintptr
}

// drawCheckbox paints checkboxes in the dark and contrast themes. The native
// style supplies the box, but its caption can stay black on a dark background.
func (a *app) drawCheckbox(d *customDraw) (uintptr, bool) {
	const customDrawCode, prePaint, skipDefault = ^uint32(11), 1, 4 // NM_CUSTOMDRAW (-12), CDDS_PREPAINT, CDRF_SKIPDEFAULT
	if !(a.theme.dark || a.theme.contrast) || d.Code != customDrawCode || d.Stage != prePaint {
		return 0, false
	}
	if style, _, _ := pGetWindowLongPtr.Call(d.Control, windowStyle); style&0xf != 3 || className(d.Control) != "Button" { // BS_AUTOCHECKBOX
		return 0, false
	}
	theme, _, _ := pOpenThemeData.Call(d.Control, uintptr(unsafe.Pointer(u16("Button"))))
	if theme == 0 {
		return 0, false
	}
	defer pCloseThemeData.Call(theme)
	const checkboxPart = 3
	state := uintptr(1) // CBS_UNCHECKEDNORMAL; the checked states follow four later.
	switch {
	case d.State&4 != 0: // CDIS_DISABLED
		state = 4
	case d.State&1 != 0: // CDIS_SELECTED
		state = 3
	case d.State&0x40 != 0: // CDIS_HOT
		state = 2
	}
	if checked(d.Control) {
		state += 4
	}
	var size struct{ W, H int32 }
	pGetThemePartSize.Call(theme, d.DC, checkboxPart, state, 0, 2, uintptr(unsafe.Pointer(&size))) // TS_DRAW
	pFillRect.Call(d.DC, uintptr(unsafe.Pointer(&d.Bounds)), a.solidBrush(a.theme.window.background))
	top := d.Bounds.Top + (d.Bounds.Bottom-d.Bounds.Top-size.H)/2
	box := rect{d.Bounds.Left, top, d.Bounds.Left + size.W, top + size.H}
	pDrawThemeBackground.Call(theme, d.DC, checkboxPart, state, uintptr(unsafe.Pointer(&box)), 0)

	font, _, _ := pSendMessage.Call(d.Control, 0x31, 0, 0) // WM_GETFONT
	old, _, _ := pSelectObject.Call(d.DC, font)
	defer pSelectObject.Call(d.DC, old)
	pSetBkMode.Call(d.DC, 1)
	pSetTextColor.Call(d.DC, a.theme.window.text)
	caption := u16(windowText(d.Control))
	text := rect{box.Right + size.W/4, d.Bounds.Top, d.Bounds.Right, d.Bounds.Bottom}
	pDrawText.Call(d.DC, uintptr(unsafe.Pointer(caption)), ^uintptr(0), uintptr(unsafe.Pointer(&text)), 0x24) // SINGLELINE | VCENTER
	if d.State&0x10 != 0 && d.State&0x200 != 0 {                                                              // CDIS_FOCUS, CDIS_SHOWKEYBOARDCUES
		pDrawText.Call(d.DC, uintptr(unsafe.Pointer(caption)), ^uintptr(0), uintptr(unsafe.Pointer(&text)), 0x424)
		pDrawFocusRect.Call(d.DC, uintptr(unsafe.Pointer(&text)))
	}
	return skipDefault, true
}
