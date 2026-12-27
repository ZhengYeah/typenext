//go:build windows && amd64

package win

import (
	"math"
	"testing"
)

func contrastRatio(a, b uintptr) float64 {
	luminance := func(color uintptr) float64 {
		channel := func(v uintptr) float64 {
			c := float64(v&0xff) / 255
			if c <= 0.04045 {
				return c / 12.92
			}
			return math.Pow((c+0.055)/1.055, 2.4)
		}
		return 0.2126*channel(color) + 0.7152*channel(color>>8) + 0.0722*channel(color>>16)
	}
	x, y := luminance(a), luminance(b)
	return (math.Max(x, y) + 0.05) / (math.Min(x, y) + 0.05)
}

func TestThemeTextIsReadable(t *testing.T) {
	for name, p := range map[string]palette{"light": lightPalette, "dark": darkPalette} {
		surfaces := map[string]surface{
			"window": p.window, "field": p.field, "preview": p.overlay, "preview footer": p.overlayFooter,
			"preview key": p.overlayKey, "preview accept key": p.overlayAccept,
			"preview progress": {p.overlay.background, p.overlayMuted}, "preview failure": {p.overlay.background, p.overlayError},
			"info": p.status[levelInfo], "warning": p.status[levelWarning], "error": p.status[levelError],
		}
		for part, s := range surfaces {
			if ratio := contrastRatio(s.background, s.text); ratio < 4.5 {
				t.Errorf("%s %s contrast is %.2f, want at least 4.5", name, part, ratio)
			}
		}
		if p.status[levelInfo] == p.status[levelWarning] || p.status[levelWarning] == p.status[levelError] {
			t.Errorf("%s severities look the same", name)
		}
	}
}

func TestContrastThemeUsesOnlySystemPairs(t *testing.T) {
	system := map[int]uintptr{5: 0x101010, 8: 0xF0F0F0, 13: 0x00FFFF, 14: 0x202020}
	p := contrastPalette(func(index int) uintptr {
		color, ok := system[index]
		if !ok {
			t.Fatalf("unexpected system color %d", index)
		}
		return color
	})
	normal, highlighted := surface{0x101010, 0xF0F0F0}, surface{0x00FFFF, 0x202020}
	if p.dark || !p.contrast || p.window != normal || p.field != normal || p.overlay != normal || p.status[levelInfo] != normal {
		t.Fatalf("ordinary surfaces do not use the window colors: %+v", p)
	}
	if p.overlayFooter != normal || p.overlayKey != normal || p.overlayAccept != highlighted {
		t.Fatalf("the preview footer does not use system pairs: %+v", p)
	}
	if p.status[levelWarning] != highlighted || p.status[levelError] != highlighted {
		t.Fatalf("warnings and errors do not use the highlight colors: %+v", p.status)
	}
}

func TestStatusSeverityCoversWholeSurface(t *testing.T) {
	a := newLayoutTestApp(t, 1)
	a.buildSettings()
	dc, _, _ := pGetDC.Call(a.window)
	defer pReleaseDC.Call(a.window, dc)
	for _, step := range []struct {
		show  func(string)
		level severity
	}{{a.setError, levelError}, {a.setWarning, levelWarning}, {a.setStatus, levelInfo}} {
		step.show("message")
		parts := 0
		for _, child := range childWindows(a.window) {
			if child != a.statusLabel && controlTag(child) != a.statusLabel {
				continue
			}
			parts++
			if brush, ok := a.controlColors(0x138, dc, child); !ok || brush != a.solidBrush(a.theme.status[step.level].background) {
				t.Errorf("severity %d did not color the whole status surface", step.level)
			}
		}
		if parts != 5 { // The text label and its four padding strips.
			t.Fatalf("status surface has %d parts", parts)
		}
		if level, _ := statusSeverity(a.shortcutLabel); level != levelInfo {
			t.Fatal("a message changed another status surface")
		}
	}
}

func TestConnectionStatusSeverity(t *testing.T) {
	a := newLayoutTestApp(t, 1)
	a.buildSettings()
	a.cfg.EnsureModelProfiles()
	check := func(name string, want severity) {
		t.Helper()
		a.refreshConnectionUI()
		if got, ok := statusSeverity(a.connectionLabel); !ok || got != want {
			t.Errorf("%s connection severity = %d, want %d", name, got, want)
		}
	}
	check("local", levelInfo)
	a.cfg.Provider, a.cfg.Endpoint, a.cfg.AllowRemote = "openai-compatible", "https://example.com/v1", true
	check("unapproved remote", levelWarning)
	u, err := a.cfg.RequestURL()
	if err != nil {
		t.Fatal(err)
	}
	a.cfg.RemoteConsent = u.String()
	check("approved remote", levelWarning)
}
