package ui

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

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

	baseDPI          = 96
	baseIconSize     = 16
	dpiProbeInterval = 1500 * time.Millisecond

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
	mu             sync.Mutex
	ni             *walk.NotifyIcon
	currentSize    int
	lastState      domain.IconState
	icons          map[domain.IconState]*walk.Icon
	cachedTrayHwnd win.HWND
	iconSetWarned  bool

	engine     *Engine
	stopCh     chan struct{}
	isDisposed atomic.Bool
}

func createNotifyIcon() (*walk.NotifyIcon, error) {
	ni, err := walk.NewNotifyIcon()
	if err != nil {
		return nil, err
	}
	_ = ni.SetToolTip(domain.AppName)
	return ni, nil
}

func newTrayIconController(e *Engine, ni *walk.NotifyIcon) *trayIconController {
	c := &trayIconController{
		ni:          ni,
		icons:       make(map[domain.IconState]*walk.Icon),
		engine:      e,
		stopCh:      make(chan struct{}),
		lastState:   iconStateUnset,
		currentSize: 0,
	}

	c.startDPIWatcher()
	return c
}

func (c *trayIconController) setState(state domain.IconState) {
	if c.isDisposed.Load() || state < 0 || int(state) >= len(trayIconResourceIDs) {
		return
	}

	c.engine.runOnUI(func() {
		c.setStateInternal(state)
	})
}

func (c *trayIconController) refreshDPI() {
	if c.isDisposed.Load() {
		return
	}

	c.engine.postUI(func() {
		c.mu.Lock()
		defer c.mu.Unlock()

		if c.lastState != iconStateUnset {
			c.setStateLocked(c.lastState)
		}
	})
}

func (c *trayIconController) dispose() {
	if c.isDisposed.Swap(true) {
		return
	}
	close(c.stopCh)

	c.engine.runOnUI(func() {
		c.mu.Lock()
		defer c.mu.Unlock()

		for state, ico := range c.icons {
			if ico != nil {
				ico.Dispose()
			}
			delete(c.icons, state)
		}

		c.ni = nil
	})
}

func (c *trayIconController) setStateInternal(state domain.IconState) {
	if c.isDisposed.Load() {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.setStateLocked(state)
}

func (c *trayIconController) setStateLocked(state domain.IconState) {
	if c.isDisposed.Load() || c.ni == nil {
		return
	}

	targetSize := c.getSystemMetricSizeLocked()
	if state == c.lastState && targetSize == c.currentSize {
		return
	}

	sizeChanged := targetSize != c.currentSize
	var oldIcons map[domain.IconState]*walk.Icon

	if sizeChanged {
		oldIcons = c.icons
		c.icons = make(map[domain.IconState]*walk.Icon)
	}

	ico := c.getIconLocked(state, targetSize)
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
	c.iconSetWarned = false

	if !c.ni.Visible() {
		_ = c.ni.SetVisible(true)
	}

	c.lastState = state

	if sizeChanged {
		c.currentSize = targetSize
		for _, oldIco := range oldIcons {
			if oldIco != nil {
				oldIco.Dispose()
			}
		}
	}
}

func (c *trayIconController) getIconLocked(state domain.IconState, targetSize int) *walk.Icon {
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

func (c *trayIconController) getSystemMetricSizeLocked() int {
	var dpi uint32

	if c.cachedTrayHwnd != 0 {
		dpi = win.GetDpiForWindow(c.cachedTrayHwnd)
		if dpi == 0 {
			c.cachedTrayHwnd = 0
		}
	}

	if dpi == 0 {
		c.cachedTrayHwnd = win.FindWindow(trayClassName, nil)
		if c.cachedTrayHwnd != 0 {
			dpi = win.GetDpiForWindow(c.cachedTrayHwnd)
		}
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

func (c *trayIconController) startDPIWatcher() {
	go func() {
		ticker := time.NewTicker(dpiProbeInterval)
		defer ticker.Stop()

		for {
			select {
			case <-c.engine.ctx.Done():
				return
			case <-c.stopCh:
				return
			case <-ticker.C:
				if c.isDisposed.Load() {
					return
				}

				c.mu.Lock()
				lastState := c.lastState
				currSize := c.currentSize
				targetSize := c.getSystemMetricSizeLocked()
				c.mu.Unlock()

				if lastState != iconStateUnset && targetSize != currSize {
					c.refreshDPI()
				}
			}
		}
	}()
}