package ui

import (
	"log/slog"

	"github.com/tailscale/walk"
	. "github.com/tailscale/walk/declarative"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/sys"
)

type dashboard struct {
	engine      *Engine
	window      *walk.MainWindow
	profileView *profileView
	lastState   domain.UIState
}

func newDashboard(e *Engine) *dashboard {
	return &dashboard{
		engine:      e,
		profileView: newProfileView(e),
	}
}

func (d *dashboard) show() {
	if d.window == nil {
		d.createWindow()
		if d.window == nil {
			return
		}
		d.window.Show()
		sys.ActivateWindow(uintptr(d.window.Handle()))
		return
	}

	hwnd := uintptr(d.window.Handle())
	if !d.window.Visible() {
		d.profileView.refreshData(d.lastState)
		sys.EnsureWindowOnScreen(hwnd)
		d.window.Show()
		sys.ActivateWindow(hwnd)
		return
	}

	sys.ActivateWindow(hwnd)
	sys.EnsureWindowOnScreen(hwnd)
}

func (d *dashboard) updateState(state domain.UIState) {
	d.lastState = state
	if d.window == nil || !d.window.Visible() {
		return
	}
	d.profileView.refreshData(state)
}

func (d *dashboard) dispose() {
	if d.window == nil {
		return
	}
	d.window.Dispose()
	d.window = nil
}

func (d *dashboard) createWindow() {
	err := MainWindow{
		AssignTo: &d.window,
		Title:    "管理配置",
		Icon:     resIDAppIcon,
		Visible:  false,
		MinSize:  Size{Width: 700, Height: 350},
		Size:     Size{Width: 780, Height: 450},
		Font:     Font{Family: "Microsoft YaHei", PointSize: 10},
		Layout:   VBox{Margins: Margins{Left: 15, Top: 15, Right: 15, Bottom: 15}, Spacing: 10},
		Children: d.profileView.declarative(),
	}.Create()

	if err != nil {
		slog.Error("创建配置管理窗口失败", "err", err)
		return
	}

	disableGhostToolbar(d.window)
	d.window.SetExitOnClose(false)
	d.window.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		*canceled = true
		d.window.Hide()
	})
	sys.CenterWindow(uintptr(d.window.Handle()))

	if len(d.lastState.ProfileItems) > 0 || d.lastState.MixedPort != 0 {
		d.profileView.refreshData(d.lastState)
	}
}