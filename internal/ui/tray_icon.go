package ui

import (
	"log/slog"
	"syscall"

	"github.com/tailscale/walk"
	"github.com/tailscale/win"

	"mihomo-tray/internal/domain"
)

const (
	resIDAppIcon     = 1
	resIDTrayDefault = 2
	resIDTrayProxy   = 3
	resIDTrayTun     = 4
	resIDTrayError   = 5
	resIDTrayStop    = 6

	baseDPI      = 96
	baseIconSize = 16

	iconStateUnset domain.IconState = -1
)

var (
	trayClassName = syscall.StringToUTF16Ptr("Shell_TrayWnd")

	trayIconResourceIDs = [...]int{
		domain.IconStop:    resIDTrayStop,
		domain.IconError:   resIDTrayError,
		domain.IconTun:     resIDTrayTun,
		domain.IconProxy:   resIDTrayProxy,
		domain.IconDefault: resIDTrayDefault,
	}
)

type trayIconController struct {
	ni            *walk.NotifyIcon
	currentSize   int
	lastState     domain.IconState
	icons         map[domain.IconState]*walk.Icon
	iconSetWarned bool
	disposed      bool
}

func createNotifyIcon() (*walk.NotifyIcon, error) {
	ni, err := walk.NewNotifyIcon()
	if err != nil {
		return nil, err
	}
	_ = ni.SetToolTip(domain.AppName)
	return ni, nil
}

func newTrayIconController(ni *walk.NotifyIcon) *trayIconController {
	return &trayIconController{
		ni:        ni,
		icons:     make(map[domain.IconState]*walk.Icon),
		lastState: iconStateUnset,
	}
}

func (c *trayIconController) setState(state domain.IconState) {
	c.applyState(state, c.currentSize == 0)
}

func (c *trayIconController) refreshDPI() {
	if c.disposed || c.lastState == iconStateUnset {
		return
	}
	c.applyState(c.lastState, true)
}

func (c *trayIconController) applyState(state domain.IconState, checkDPI bool) {
	if c.disposed || c.ni == nil || state < 0 || int(state) >= len(trayIconResourceIDs) {
		return
	}

	targetSize := c.currentSize
	if checkDPI || targetSize <= 0 {
		targetSize = getSystemMetricSize()
	}
	if state == c.lastState && targetSize == c.currentSize && c.ni.Visible() {
		return
	}

	sizeChanged := targetSize != c.currentSize
	var oldIcons map[domain.IconState]*walk.Icon

	if sizeChanged {
		oldIcons = c.icons
		c.icons = make(map[domain.IconState]*walk.Icon)
	}

	ico := c.getIcon(state, targetSize)
	if ico == nil {
		if sizeChanged {
			c.icons = oldIcons
		}
		return
	}

	if err := c.ni.SetIcon(ico); err != nil {
		if !c.iconSetWarned {
			slog.Warn("更新托盘图标失败", "err", err)
			c.iconSetWarned = true
		}
		if sizeChanged {
			ico.Dispose()
			c.icons = oldIcons
		}
		return
	}

	if sizeChanged {
		c.currentSize = targetSize
		for _, oldIco := range oldIcons {
			if oldIco != nil {
				oldIco.Dispose()
			}
		}
	}

	if !c.ni.Visible() {
		if err := c.ni.SetVisible(true); err != nil {
			if !c.iconSetWarned {
				slog.Warn("显示托盘图标失败", "err", err)
				c.iconSetWarned = true
			}
			return
		}
	}

	c.iconSetWarned = false
	c.lastState = state
}

func (c *trayIconController) dispose() {
	if c.disposed {
		return
	}
	c.disposed = true

	for state, ico := range c.icons {
		if ico != nil {
			ico.Dispose()
		}
		delete(c.icons, state)
	}
	c.ni = nil
}

func (c *trayIconController) getIcon(state domain.IconState, targetSize int) *walk.Icon {
	if ico, ok := c.icons[state]; ok && ico != nil {
		return ico
	}

	resID := trayIconResourceIDs[state]
	if resID <= 0 {
		return nil
	}

	ico, err := walk.NewIconFromResourceIdWithSize(resID, walk.Size{
		Width:  targetSize,
		Height: targetSize,
	})
	if err != nil || ico == nil {
		ico, err = walk.NewIconFromResourceId(resID)
		if err != nil || ico == nil {
			slog.Error("加载托盘图标资源失败", "id", resID, "err", err)
			return nil
		}
	}

	c.icons[state] = ico
	return ico
}

func getSystemMetricSize() int {
	var dpi uint32

	if hwnd := win.FindWindow(trayClassName, nil); hwnd != 0 {
		dpi = win.GetDpiForWindow(hwnd)
	}
	if dpi == 0 {
		if hdc := win.GetDC(0); hdc != 0 {
			dpi = uint32(win.GetDeviceCaps(hdc, win.LOGPIXELSY))
			win.ReleaseDC(0, hdc)
		}
	}
	if dpi == 0 {
		dpi = baseDPI
	}

	if size := int(win.GetSystemMetricsForDpi(win.SM_CXSMICON, dpi)); size > 0 {
		return size
	}
	return walk.IntFrom96DPI(baseIconSize, int(dpi))
}
