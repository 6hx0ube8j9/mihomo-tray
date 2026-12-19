package ui

import (
	"log/slog"

	"github.com/tailscale/walk"
	. "github.com/tailscale/walk/declarative"

	"mihomo-tray/internal/sys"
)

type editorConfig struct {
	Title         string
	Width         int
	MinHeight     int
	Widgets       []Widget
	OnAccept      func(dlg *walk.Dialog) bool
	AcceptBtnText string
	CancelBtnText string
	OnReady       func(dlg *walk.Dialog)
}

func runEditor(owner walk.Form, cfg editorConfig) bool {
	if cfg.AcceptBtnText == "" {
		cfg.AcceptBtnText = "保存"
	}
	if cfg.CancelBtnText == "" {
		cfg.CancelBtnText = "取消"
	}

	hActive := sys.GetForegroundWindow()

	var dlg *walk.Dialog
	var acceptPB, cancelPB *walk.PushButton

	submit := func() {
		if cfg.OnAccept != nil && !cfg.OnAccept(dlg) {
			return
		}
		dlg.Accept()
	}

	btnSize := Size{Width: 80, Height: 26}
	layoutChildren := make([]Widget, 0, len(cfg.Widgets)+2)
	layoutChildren = append(layoutChildren, cfg.Widgets...)
	if cfg.MinHeight > 0 {
		layoutChildren = append(layoutChildren, VSpacer{})
	}
	layoutChildren = append(layoutChildren,
		Composite{
			Layout: HBox{Margins: Margins{Top: 4}, Spacing: 10},
			Children: []Widget{
				HSpacer{},
				PushButton{
					AssignTo:  &acceptPB,
					Text:      cfg.AcceptBtnText,
					MinSize:   btnSize,
					OnClicked: submit,
				},
				PushButton{
					AssignTo:  &cancelPB,
					Text:      cfg.CancelBtnText,
					MinSize:   btnSize,
					OnClicked: func() { dlg.Cancel() },
				},
			},
		},
	)

	err := Dialog{
		AssignTo:  &dlg,
		Title:     cfg.Title,
		MinSize:   Size{Width: cfg.Width, Height: cfg.MinHeight},
		Font:      Font{Family: "Microsoft YaHei", PointSize: 9},
		Layout:    VBox{Margins: Margins{Left: 15, Top: 12, Right: 15, Bottom: 12}, Spacing: 8},
		Children:  layoutChildren,
		FixedSize: true,
	}.Create(owner)

	if err != nil {
		slog.Error("创建编辑窗口失败", "title", cfg.Title, "err", err)
		return false
	}

	var dlgIcon *walk.Icon
	if icon, iconErr := walk.NewIconFromResourceId(resIDAppIcon); iconErr == nil {
		dlgIcon = icon
		_ = dlg.SetIcon(icon)
	}

	dlg.SetSuspended(true)
	cleanupKeyFlow := setupDialogKeyFlow(dlg, acceptPB, cancelPB)
	defer func() {
		cleanupKeyFlow()
		dlg.Dispose()
		if dlgIcon != nil {
			dlgIcon.Dispose()
		}
	}()

	if cfg.OnReady != nil {
		cfg.OnReady(dlg)
	}
	dlg.SetSuspended(false)

	visibleOwnerHwnd := func() uintptr {
		if owner != nil && owner.Visible() {
			return uintptr(owner.Handle())
		}
		return 0
	}

	center := func() {
		sys.CenterWindowOnOwner(uintptr(dlg.Handle()), visibleOwnerHwnd())
	}

	center()

	var sizeChangedHandle int
	autoCenterActive := true
	stopAutoCenter := func() {
		if !autoCenterActive {
			return
		}
		autoCenterActive = false
		dlg.SizeChanged().Detach(sizeChangedHandle)
	}

	// With FixedSize: true, walk may defer final height calculation past initial layout;
	// re-centering on SizeChanged only during startup prevents a downward visual offset
	// without snapping back when dragged across different-DPI monitors.
	sizeChangedHandle = dlg.SizeChanged().Attach(func() {
		if !autoCenterActive {
			return
		}
		center()
	})
	dlg.Starting().Attach(func() {
		if app := walk.App(); app != nil {
			app.Synchronize(stopAutoCenter)
		} else {
			stopAutoCenter()
		}
	})
	defer stopAutoCenter()

	dlg.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		if hwnd := visibleOwnerHwnd(); hwnd != 0 {
			sys.ActivateWindow(hwnd)
			return
		}
		sys.ActivateWindow(hActive)
	})

	return dlg.Run() == walk.DlgCmdOK
}