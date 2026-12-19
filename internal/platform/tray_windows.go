//go:build windows

package platform

import (
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/hkdb/aerion/internal/logging"
	"golang.org/x/sys/windows"
)

// System tray implementation via Shell_NotifyIconW, following the same
// pattern as sleep_windows.go: a hidden window + Win32 message loop on a
// locked OS thread, with a package-level singleton so the WndProc callback
// can reach the Go instance. The user32 procs, the wndClassExW/point/msg
// types and hwndMessage are declared in sleep_windows.go and reused here.

const (
	// Shell_NotifyIconW message types
	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	// NOTIFYICONDATAW flags
	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	// Tray callback message (WM_APP + 1) and mouse notifications we act on.
	wmAppTrayCallback = 0x8001
	wmLButtonUp       = 0x0202
	wmLButtonDblClk   = 0x0203
	wmRButtonUp       = 0x0205
	wmNull            = 0x0000

	// Context menu
	mfString       = 0x0000
	tpmRetCmd      = 0x0100
	tpmRightAlign  = 0x0008
	tpmBottomAlign = 0x0020

	trayMenuShow = uintptr(1)
	trayMenuQuit = uintptr(2)

	// Desired icon size fallback; the actual size is queried from the
	// system small-icon metric at runtime (usually 16, 20 or 24 px).
	trayIconSize = 32

	// GetSystemMetrics index for the small icon width/height.
	smCXSMIcon = 49

	// ICO resource format version accepted by CreateIconFromResourceEx.
	icoFormatVer = 0x00030000
)

var (
	shell32              = windows.NewLazySystemDLL("shell32.dll")
	procShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")

	// New procs on the user32 var declared in sleep_windows.go.
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procCreatePopupMenu          = user32.NewProc("CreatePopupMenu")
	procAppendMenuW              = user32.NewProc("AppendMenuW")
	procDestroyMenu              = user32.NewProc("DestroyMenu")
	procTrackPopupMenuEx         = user32.NewProc("TrackPopupMenuEx")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procGetCursorPos             = user32.NewProc("GetCursorPos")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procDestroyIcon              = user32.NewProc("DestroyIcon")
	procRegisterWindowMessageW   = user32.NewProc("RegisterWindowMessageW")
	procGetSystemMetrics         = user32.NewProc("GetSystemMetrics")
)

// notifyIconDataW is NOTIFYICONDATAW. Field order and types mirror the Win32
// definition so Go's natural alignment reproduces the C layout on 64-bit.
type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32 // union: uTimeout / uVersion
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     uintptr
}

// windowsTray is a Shell_NotifyIconW-backed tray icon.
type windowsTray struct {
	iconData  []byte
	tooltip   string
	callbacks TrayCallbacks

	mu       sync.Mutex // guards running/hwnd/hIcon/nid
	running  bool
	hwnd     uintptr
	threadID uint32
	hIcon    uintptr
	nid      notifyIconDataW
	wg       sync.WaitGroup
}

// activeTray is the package-level singleton the WndProc dispatches to
// (NewCallback can't capture Go state).
var activeTray *windowsTray

// taskbarCreatedMsg is the registered "TaskbarCreated" message id, broadcast
// by the shell when the taskbar is (re)created — e.g. after explorer.exe
// restarts — at which point the old icon is gone and must be re-added.
var taskbarCreatedMsg uint32

// NewTray creates a system tray icon from raw .ico bytes. Returns nil when
// the platform has no tray support or no icon data was provided — callers
// must treat nil as "no tray, carry on".
func NewTray(icon []byte, tooltip string, callbacks TrayCallbacks) Tray {
	if len(icon) == 0 {
		return nil
	}
	return &windowsTray{iconData: icon, tooltip: tooltip, callbacks: callbacks}
}

// trayWndProc handles the tray callback message (mouse events on the icon)
// and TaskbarCreated (re-add the icon after an explorer restart).
func trayWndProc(hwnd, umsg, wParam, lParam uintptr) uintptr {
	t := activeTray
	if t != nil {
		switch umsg {
		case wmAppTrayCallback:
			// Legacy (pre-NIM_SETVERSION) semantics: LOWORD(lParam) is the
			// mouse message, wParam the icon ID.
			switch uint32(lParam) & 0xFFFF {
			case wmLButtonUp, wmLButtonDblClk:
				if t.callbacks.OnShow != nil {
					go t.callbacks.OnShow()
				}
			case wmRButtonUp:
				t.showMenu(hwnd)
			}
			return 0
		default:
			if taskbarCreatedMsg != 0 && umsg == uintptr(taskbarCreatedMsg) {
				t.mu.Lock()
				running := t.running
				t.mu.Unlock()
				if running {
					t.readdIcon()
				}
			}
		}
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, umsg, wParam, lParam)
	return ret
}

// showMenu shows the tray context menu. Runs on the tray message-loop thread
// (TrackPopupMenuEx must be called from the window's owning thread).
func (t *windowsTray) showMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	showLabel, _ := windows.UTF16PtrFromString("Show Aerion")
	quitLabel, _ := windows.UTF16PtrFromString("Quit Aerion")
	procAppendMenuW.Call(menu, mfString, trayMenuShow, uintptr(unsafe.Pointer(showLabel)))
	procAppendMenuW.Call(menu, mfString, trayMenuQuit, uintptr(unsafe.Pointer(quitLabel)))

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

	// Foreground + WM_NULL dance (KB135788) so the menu dismisses when the
	// user clicks elsewhere.
	procSetForegroundWindow.Call(hwnd)

	cmd, _, _ := procTrackPopupMenuEx.Call(
		menu,
		tpmRetCmd|tpmRightAlign|tpmBottomAlign,
		uintptr(uint32(pt.x)), uintptr(uint32(pt.y)),
		hwnd,
		0,
	)
	procPostMessageW.Call(hwnd, wmNull, 0, 0)

	switch cmd {
	case trayMenuShow:
		if t.callbacks.OnShow != nil {
			go t.callbacks.OnShow()
		}
	case trayMenuQuit:
		if t.callbacks.OnQuit != nil {
			go t.callbacks.OnQuit()
		}
	}
}

// iconDirEntry is an ICONDIRENTRY from a .ico file's directory.
type iconDirEntry struct {
	bWidth        uint8
	bHeight       uint8
	bColorCount   uint8
	bReserved     uint8
	wPlanes       uint16
	wBitCount     uint16
	dwBytesInRes  uint32
	dwImageOffset uint32
}

// bestIconImage parses a .ico file and returns the byte range of the image
// closest to the desired size. A .ico is a DIRECTORY of images (BITMAPINFOHEADER
// DIBs or PNGs) plus a header; CreateIconFromResourceEx wants a single image's
// bits (RT_ICON), not the whole file — passing the whole file fails or yields
// a blank icon. Width byte 0 means 256 (PNG entries).
func bestIconImage(ico []byte, desired int) (offset, size int, ok bool) {
	if len(ico) < 6 {
		return 0, 0, false
	}
	// Reserved must be 0 and type 1 (icon).
	if ico[0] != 0 || ico[1] != 0 || ico[2] != 1 {
		return 0, 0, false
	}
	count := int(ico[4]) | int(ico[5])<<8
	if count == 0 || len(ico) < 6+count*16 {
		return 0, 0, false
	}
	best := -1 << 30
	for i := range count {
		e := (*iconDirEntry)(unsafe.Pointer(&ico[6+i*16]))
		w := int(e.bWidth)
		if w == 0 {
			w = 256
		}
		if int(e.dwImageOffset)+int(e.dwBytesInRes) > len(ico) {
			continue // corrupt entry
		}
		diff := w - desired
		if diff < 0 {
			diff = -diff
		}
		if score := -diff; score > best {
			best = score
			offset = int(e.dwImageOffset)
			size = int(e.dwBytesInRes)
		}
	}
	return offset, size, best > -1<<30
}

// createHICON builds an HICON from raw .ico bytes: pick the entry closest to
// the tray's small-icon size (SM_CXSMICON, DPI-scaled), then hand that one
// image's bits to CreateIconFromResourceEx.
func createHICON(ico []byte) uintptr {
	log := logging.WithComponent("tray")

	desired := trayIconSize
	if sm, _, _ := procGetSystemMetrics.Call(smCXSMIcon); sm > 0 && sm <= 64 {
		desired = int(sm)
	}

	offset, size, ok := bestIconImage(ico, desired)
	if !ok {
		log.Warn().Msg("No usable image entry found in tray icon data")
		return 0
	}
	h, _, _ := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&ico[offset])),
		uintptr(size),
		1, // fIcon = TRUE
		icoFormatVer,
		uintptr(desired), uintptr(desired),
		0, // LR_DEFAULTCOLOR
	)
	if h == 0 {
		log.Warn().Int("offset", offset).Int("size", size).Int("desired", desired).
			Msg("CreateIconFromResourceEx failed for tray icon")
	}
	return h
}

// buildNID assembles the NOTIFYICONDATAW for this tray.
func (t *windowsTray) buildNID(hwnd, hIcon uintptr) notifyIconDataW {
	nid := notifyIconDataW{
		cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:             hwnd,
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: wmAppTrayCallback,
		hIcon:            hIcon,
	}
	r := []rune(t.tooltip)
	if len(r) > 127 {
		r = r[:127]
	}
	for i, c := range r {
		nid.szTip[i] = uint16(c)
	}
	return nid
}

// readdIcon restores the icon after a TaskbarCreated broadcast (explorer
// restart). NIM_ADD with the same hWnd/uID replaces the (dead) registration.
func (t *windowsTray) readdIcon() {
	t.mu.Lock()
	nid := t.nid
	t.mu.Unlock()
	if nid.hWnd == 0 {
		return
	}
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
}

// registerTrayClassOnce registers the "AerionTray" window class exactly once
// per process. Window classes are never unregistered (no UnregisterClass on
// shutdown here), so a Stop/Start cycle must NOT try to register again —
// RegisterClassExW fails with ERROR_CLASS_ALREADY_EXISTS.
var (
	registerTrayClassOnce sync.Once
	trayClassErr          error
)

func registerTrayClass() error {
	registerTrayClassOnce.Do(func() {
		className, _ := windows.UTF16PtrFromString("AerionTray")
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   windows.NewCallback(trayWndProc),
			lpszClassName: className,
		}
		atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			trayClassErr = err
		}
	})
	return trayClassErr
}

// Start creates the hidden tray window, registers the icon, and runs the
// message loop on a dedicated locked thread.
func (t *windowsTray) Start() error {
	log := logging.WithComponent("tray")

	t.mu.Lock()
	if t.running {
		t.mu.Unlock()
		return nil
	}
	t.running = true
	t.mu.Unlock()

	activeTray = t

	// Register "TaskbarCreated" so we can survive explorer restarts.
	name, _ := windows.UTF16PtrFromString("TaskbarCreated")
	id, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(name)))
	taskbarCreatedMsg = uint32(id)

	ready := make(chan error, 1)

	t.wg.Go(func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		t.threadID = windows.GetCurrentThreadId()

		if err := registerTrayClass(); err != nil {
			ready <- err
			return
		}

		className, _ := windows.UTF16PtrFromString("AerionTray")

		// Hidden top-level window (NOT message-only): the tray context menu
		// needs SetForegroundWindow to dismiss correctly, and message-only
		// windows can never become foreground.
		hwnd, _, err := procCreateWindowExW.Call(
			0, // dwExStyle
			uintptr(unsafe.Pointer(className)),
			0, // lpWindowName
			0, // dwStyle = 0: never visible, no taskbar button
			0, 0, 0, 0,
			0, // hWndParent = NULL (top-level)
			0, 0, 0,
		)
		if hwnd == 0 {
			ready <- err
			return
		}

		hIcon := createHICON(t.iconData)
		nid := t.buildNID(hwnd, hIcon)

		t.mu.Lock()
		t.hwnd = hwnd
		t.hIcon = hIcon
		t.nid = nid
		t.mu.Unlock()

		// Explorer may briefly be down during login; retry the add so the
		// icon doesn't just silently never appear.
		added := false
		var addErr error
		for i := 0; i < 10 && !added; i++ {
			ret, _, callErr := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
			if ret != 0 {
				added = true
				break
			}
			addErr = callErr
			time.Sleep(200 * time.Millisecond)
		}
		if !added {
			procDestroyWindow.Call(hwnd)
			if hIcon != 0 {
				procDestroyIcon.Call(hIcon)
			}
			t.mu.Lock()
			t.hwnd = 0
			t.hIcon = 0
			t.mu.Unlock()
			ready <- fmt.Errorf("Shell_NotifyIconW NIM_ADD failed: %w", addErr)
			return
		}

		ready <- nil

		// Win32 message loop (same shape as sleep_windows.go).
		var m msg
		for {
			ret, _, _ := procGetMessageW.Call(
				uintptr(unsafe.Pointer(&m)),
				0, 0, 0,
			)
			if ret == 0 || ret == ^uintptr(0) {
				// WM_QUIT or error
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}

		procDestroyWindow.Call(hwnd)
		t.mu.Lock()
		hIcon = t.hIcon
		t.hwnd = 0
		t.hIcon = 0
		t.mu.Unlock()
		if hIcon != 0 {
			procDestroyIcon.Call(hIcon)
		}
	})

	if err := <-ready; err != nil {
		t.mu.Lock()
		t.running = false
		t.mu.Unlock()
		activeTray = nil
		log.Warn().Err(err).Msg("Failed to create system tray icon")
		return err
	}

	log.Info().Msg("System tray icon started")
	return nil
}

// Stop removes the icon and tears down the tray thread.
func (t *windowsTray) Stop() {
	log := logging.WithComponent("tray")

	t.mu.Lock()
	running := t.running
	nid := t.nid
	t.running = false
	t.mu.Unlock()
	if !running {
		return
	}

	// Remove the icon first so it never visibly outlives the app.
	if nid.hWnd != 0 {
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	}

	// Unblocks GetMessageW on the tray thread.
	if t.threadID != 0 {
		const wmQuitMsg = 0x0012
		procPostThreadMessageW.Call(uintptr(t.threadID), wmQuitMsg, 0, 0)
	}
	t.wg.Wait()

	activeTray = nil

	log.Info().Msg("System tray icon stopped")
}

// SetTooltip updates the hover tooltip (e.g. "Aerion — 3 unread").
func (t *windowsTray) SetTooltip(tooltip string) {
	t.mu.Lock()
	nid := t.nid
	t.mu.Unlock()
	if nid.hWnd == 0 {
		return
	}

	for i := range nid.szTip {
		nid.szTip[i] = 0
	}
	r := []rune(tooltip)
	if len(r) > 127 {
		r = r[:127]
	}
	for i, c := range r {
		nid.szTip[i] = uint16(c)
	}
	nid.uFlags = nifTip

	t.mu.Lock()
	t.nid = nid
	t.mu.Unlock()
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}
