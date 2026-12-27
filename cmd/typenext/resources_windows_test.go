//go:build windows && amd64

package main

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// The build scripts link the checked-in resource object without compiling it.
// Catch an object that lost the manifest or no longer matches its source.
func TestEmbeddedManifestMatchesSource(t *testing.T) {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	const manifestID, manifestType = 1, 24 // assets/typenext.rc, RT_MANIFEST
	resource, _, err := kernel32.NewProc("FindResourceW").Call(0, manifestID, manifestType)
	if resource == 0 {
		t.Fatalf("find embedded manifest: %v", err)
	}
	size, _, _ := kernel32.NewProc("SizeofResource").Call(0, resource)
	handle, _, err := kernel32.NewProc("LoadResource").Call(0, resource)
	if handle == 0 || size == 0 {
		t.Fatalf("load embedded manifest: size=%d: %v", size, err)
	}
	embedded := make([]byte, size)
	copied := uintptr(0)
	process, _ := syscall.GetCurrentProcess()
	if ok, _, err := kernel32.NewProc("ReadProcessMemory").Call(uintptr(process), handle, uintptr(unsafe.Pointer(&embedded[0])), size, uintptr(unsafe.Pointer(&copied))); ok == 0 || copied != size {
		t.Fatalf("read embedded manifest: %v", err)
	}
	source, err := os.ReadFile("../../assets/typenext.manifest")
	if err != nil {
		t.Fatal(err)
	}
	normalize := func(b []byte) string { return strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n")) }
	if normalize(embedded) != normalize(source) {
		t.Fatal("embedded manifest is out of date; rebuild the resource object as described in assets/typenext.rc")
	}
}
