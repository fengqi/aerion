//go:build windows

package platform

import (
	"os"
	"testing"
	"unsafe"
)

// TestNotifyIconDataLayout guards the NOTIFYICONDATAW Go struct against
// accidental field changes: on 64-bit Windows the C layout is 976 bytes.
func TestNotifyIconDataLayout(t *testing.T) {
	if got := unsafe.Sizeof(notifyIconDataW{}); got != 976 {
		t.Errorf("notifyIconDataW size = %d, want 976 (Win64 NOTIFYICONDATAW)", got)
	}
}

// TestCreateHICONFromICO verifies createHICON against the real icon.ico.
func TestCreateHICONFromICO(t *testing.T) {
	data, err := os.ReadFile("../../build/windows/icon.ico")
	if err != nil {
		t.Skipf("icon.ico not available: %v", err)
	}

	// Informational: confirm the diagnosis that the WHOLE .ico file is not
	// valid input for CreateIconFromResourceEx (it is a directory, not
	// RT_ICON bits). If this ever returns non-zero, fine — but the parsed
	// path below is the correct one.
	hWhole, _, _ := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data)),
		1, icoFormatVer, trayIconSize, trayIconSize, 0,
	)
	t.Logf("HICON from whole .ico file: %#x (expected 0: directory header is not RT_ICON bits)", hWhole)
	if hWhole != 0 {
		procDestroyIcon.Call(hWhole)
	}

	// The function under test: must find the best-matching image entry and
	// produce a usable HICON.
	h := createHICON(data)
	if h == 0 {
		t.Fatal("createHICON returned 0 — no usable image entry in icon.ico")
	}
	defer procDestroyIcon.Call(h)

	// bestIconImage sanity: offsets in range.
	offset, size, ok := bestIconImage(data, trayIconSize)
	if !ok {
		t.Fatal("bestIconImage found no entry")
	}
	if offset < 0 || size <= 0 || offset+size > len(data) {
		t.Fatalf("bestIconImage returned out-of-range slice: offset=%d size=%d len=%d", offset, size, len(data))
	}
	t.Logf("best entry for %dpx: offset=%d size=%d -> HICON %#x", trayIconSize, offset, size, h)
}
