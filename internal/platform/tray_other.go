//go:build !windows

package platform

import "github.com/hkdb/aerion/internal/logging"

// NewTray creates a system tray icon. Returns nil on platforms without tray
// support — callers must treat nil as "no tray, carry on".
//
// Windows has a full Shell_NotifyIconW implementation (tray_windows.go).
// Linux (StatusNotifierItem over D-Bus) and macOS (NSStatusItem) are not
// implemented yet; background mode keeps working there, just without a tray.
func NewTray(icon []byte, tooltip string, callbacks TrayCallbacks) Tray {
	log := logging.WithComponent("tray")
	log.Debug().Msg("System tray not supported on this platform")
	return nil
}
