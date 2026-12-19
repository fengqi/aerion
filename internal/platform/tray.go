package platform

// TrayCallbacks are the actions the tray icon exposes.
type TrayCallbacks struct {
	// OnShow is invoked when the user activates the icon (left click /
	// double click / "Show" menu item): bring the main window back.
	OnShow func()
	// OnQuit is invoked from the tray context menu's quit item.
	OnQuit func()
}

// Tray is a system tray (notification area) icon that keeps background mode
// reachable: click to reopen the window, right-click for the context menu.
type Tray interface {
	// Start creates the tray icon. Returns an error if the platform tray
	// is unavailable; the app carries on without a tray in that case.
	Start() error
	// Stop removes the tray icon and releases its resources. Safe to call
	// on a tray that never started.
	Stop()
	// SetTooltip updates the hover tooltip (e.g. unread count).
	SetTooltip(tooltip string)
}
