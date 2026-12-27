//go:build windows && amd64

package uia

import (
	"context"
	"testing"
	"typenext/internal/core"
	"unicode/utf16"
)

// Lay out a browser page around the focused field. The caret follows Chromium:
// after the last character, it is reported one position beyond the field.
func (f *testInspectFixture) setPage(before, field, after string, caret int32) {
	p := f.boundary.provider
	p.text = utf16.Encode([]rune(before + field + after))
	f.boundary.start = int32(len(utf16.Encode([]rune(before))))
	f.boundary.end = f.boundary.start + int32(len(utf16.Encode([]rune(field))))
	p.pastEnd = f.boundary.end + 1
	position := f.boundary.start + caret
	if position == f.boundary.end {
		position++
	}
	f.caret.start, f.caret.end = position, position
}

// Gmail's draft status and LinkedIn's search results change next to the focused field.
// They must be neither read as context nor mistaken for an edit.
func TestReadContextIgnoresPageChangesOutsideField(t *testing.T) {
	const field = "Thank you for"
	for _, tc := range []struct {
		name           string
		caret          int32
		prefix, suffix string
	}{
		{"caret at end", 13, field, ""},
		{"caret in middle", 6, "Thank ", "you for"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestInspectFixture(true)
			w := &Worker{host: Host{
				Foreground:  func() uintptr { return 7 },
				ProcessOf:   func(uintptr) (uint32, string, error) { return 1, "chrome.exe", nil },
				Composing:   func(uintptr) bool { return false },
				NativeCaret: func(uintptr) (int32, int32, int32, bool) { return 1, 2, 3, true },
			}}
			defer w.caret.close()
			cfg := core.Config{AllowedApps: []string{"chrome.exe"}, PrefixChars: 1000, SuffixChars: 200}
			read := func() core.TextContext {
				t.Helper()
				got, err := w.readContext(context.Background(), &f.client.comObject, cfg, 0, &w.caret, true)
				if err != nil {
					t.Fatal(err)
				}
				for _, span := range f.boundary.provider.reads {
					if span[0] < f.boundary.start || span[1] > f.boundary.end {
						t.Errorf("read %v outside the field [%d,%d]", span, f.boundary.start, f.boundary.end)
					}
				}
				f.boundary.provider.reads = nil
				return got
			}

			f.setPage("New Message ", field, " Send", tc.caret)
			first := read()
			if first.Prefix != tc.prefix || first.Suffix != tc.suffix {
				t.Fatalf("context = %q | %q, want %q | %q", first.Prefix, first.Suffix, tc.prefix, tc.suffix)
			}
			f.setPage("3 unread. Draft saved ", field, " result one, result two", tc.caret)
			if read().Fingerprint() != first.Fingerprint() {
				t.Error("page change outside the field invalidated the suggestion")
			}
			f.setPage("New Message ", field, " Send", 5)
			if read().Fingerprint() == first.Fingerprint() {
				t.Error("moved caret was accepted")
			}
			f.setPage("New Message ", "Thank me, for", " Send", tc.caret)
			if read().Fingerprint() == first.Fingerprint() {
				t.Error("edited field was accepted")
			}
		})
	}
}
