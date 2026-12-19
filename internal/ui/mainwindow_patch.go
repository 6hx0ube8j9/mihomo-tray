package ui

import "github.com/tailscale/walk"

// Workaround for tailscale/walk bug (Commit 3490772, 2024-12-03).
// Upstream forces WS_VISIBLE on the default toolbar, currently known to only affect MainWindow.
// This empty toolbar overlaps top UI elements. Manually hiding it restores the correct layout.
func disableGhostToolbar(win *walk.MainWindow) {
	if win == nil {
		return
	}
	if tb := win.ToolBar(); tb != nil {
		tb.SetVisible(false)
		tb.Dispose()
	}
}
