package app

import (
	"github.com/hkdb/aerion/internal/logging"
	"github.com/hkdb/aerion/internal/platform"
)

// ============================================================================
// System Tray (background mode affordance)
// ============================================================================

// initTray starts the system tray icon at startup when background mode
// (run_background) is enabled — including the start-hidden case, where the
// tray is the ONLY way back into the app.
func (a *App) initTray() {
	runBg, err := a.settingsStore.GetRunBackground()
	if err != nil {
		log := logging.WithComponent("app.tray")
		log.Debug().Err(err).Msg("Failed to read run_background setting, skipping tray init")
		return
	}
	if runBg {
		a.startTray()
	}
}

// startTray creates and shows the tray icon. Idempotent: safe to call when
// the window is hidden to background, when the setting is toggled on, etc.
func (a *App) startTray() {
	log := logging.WithComponent("app.tray")

	if a.tray != nil {
		return
	}

	tray := platform.NewTray(a.TrayIcon, "Aerion", platform.TrayCallbacks{
		OnShow: a.ShowWindow,
		OnQuit: a.QuitApp,
	})
	if tray == nil {
		// Platform without tray support — background mode still works,
		// there's just no icon to bring the window back. Single-instance
		// relaunch and notifications still cover that.
		log.Debug().Msg("System tray not supported on this platform")
		return
	}
	if err := tray.Start(); err != nil {
		log.Warn().Err(err).Msg("Failed to start system tray")
		return
	}
	a.tray = tray
	log.Info().Msg("System tray icon started")
}

// stopTray removes the tray icon if present.
func (a *App) stopTray() {
	if a.tray == nil {
		return
	}
	a.tray.Stop()
	a.tray = nil
	log := logging.WithComponent("app.tray")
	log.Info().Msg("System tray icon stopped")
}
