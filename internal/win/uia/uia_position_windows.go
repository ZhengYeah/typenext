//go:build windows && amd64

package uia

import (
	"fmt"
	"unsafe"
)

const maxStableCaretOffset = 8192

// stableCaretOffset identifies a collapsed caret using only ranges from the current capture.
// Browser providers can retire older ranges when unrelated page content changes, even while the focused textbox and caret stay put.
// Large documents and providers without exact character movement fall back to the retained-range identity.
// No text or selection is read or modified here.
func stableCaretOffset(pattern, caret *comObject) (string, bool) {
	if pattern == nil || caret == nil {
		return "", false
	}
	document, err := documentRange(pattern)
	if err != nil {
		return "", false
	}
	defer release(document)
	position, offset, ok := moveToDocumentStart(caret, document)
	defer release(position)
	if !ok {
		return "", false
	}

	// Character requests can be normalized or promoted to another unit by a provider.
	// Trust the count only when moving it forward returns exactly to the original caret, with both endpoints unchanged.
	var returned int32
	hr := comCall(position, 14, 0, 0, uintptr(offset), uintptr(unsafe.Pointer(&returned)))
	if failed(hr) || returned != offset || !sameRangeEndpoints(position, caret) {
		return "", false
	}
	return fmt.Sprintf("uia-offset:%d", offset), true
}

// moveToDocumentStart clones the caret and extends it back to exactly the document start,
// returning the number of characters moved. The caller releases the clone, even on failure.
func moveToDocumentStart(caret, document *comObject) (*comObject, int32, bool) {
	// Native editors stop at the start of their document, so one move is enough.
	position, moved, comparison, ok := moveBack(caret, document, maxStableCaretOffset)
	if !ok || comparison >= 0 {
		// A positive comparison means the limit was exhausted before the start.
		return position, moved, ok && comparison == 0
	}
	release(position)

	// Browsers keep moving into the page around the focused field.
	// Take growing steps back from the caret, then halve the remaining distance once a step overshoots.
	position, err := cloneRange(caret)
	if err != nil {
		return nil, 0, false
	}
	if comparison, err = compareEndpoint(position, 0, document, 0); err != nil || comparison <= 0 {
		return position, 0, err == nil && comparison == 0
	}
	// The start is always fewer than bound characters before position.
	offset, bound := int32(0), int32(maxStableCaretOffset)
	for step := int32(64); bound > 1; step *= 2 {
		if half := (bound + 1) / 2; step > half {
			step = half
		}
		next, moved, comparison, ok := moveBack(position, document, step)
		if !ok || moved == 0 {
			release(next)
			return position, 0, false
		}
		if comparison < 0 {
			release(next)
			bound = step
			continue
		}
		release(position)
		position = next
		offset += moved
		bound -= moved
		if comparison == 0 {
			return position, offset, true
		}
	}
	return position, 0, false
}

// moveBack moves the start of a clone back by at most count characters.
// The comparison is negative when it passed the document start.
func moveBack(from, document *comObject, count int32) (position *comObject, moved, comparison int32, ok bool) {
	position, err := cloneRange(from)
	if err != nil {
		return nil, 0, 0, false
	}
	hr := comCall(position, 14, 0, 0, uintptr(int64(-count)), uintptr(unsafe.Pointer(&moved))) // Start, Character
	if failed(hr) || moved > 0 || moved < -count {
		return position, 0, 0, false
	}
	comparison, err = compareEndpoint(position, 0, document, 0)
	return position, -moved, comparison, err == nil
}
