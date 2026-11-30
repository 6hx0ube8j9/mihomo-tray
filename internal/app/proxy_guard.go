package app

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
)

const proxyDisableDebounce = 500 * time.Millisecond

type ProxyGuard struct {
	cfg           *config.Manager
	st            *state.RuntimeState
	onAlert       func(title, msg string)
	onStateChange func()

	mu              sync.Mutex
	lastAppliedPort string
	checkingDisable atomic.Bool
}

func NewProxyGuard(cfg *config.Manager, st *state.RuntimeState, onAlert func(title, msg string), onStateChange func()) *ProxyGuard {
	return &ProxyGuard{
		cfg:           cfg,
		st:            st,
		onAlert:       onAlert,
		onStateChange: onStateChange,
	}
}

func (g *ProxyGuard) SetProxy(enable bool) error {
	if g.st.IsExiting() {
		return nil
	}

	if !enable {
		g.disableInternal()
		return nil
	}

	if g.st.GetPhase() != domain.PhaseRunning {
		return errKernelNotReady
	}

	portStr, hasPort := g.cfg.GetConfig().EffectiveSystemProxyPortStr()
	if !hasPort {
		return errNoProxyPort
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	if err := sys.EnableSystemProxy(portStr); err != nil {
		return err
	}

	g.cfg.Update(func(c *domain.TrayConfig) {
		c.General.SystemProxy = true
	})
	g.lastAppliedPort = portStr
	return nil
}

func (g *ProxyGuard) Sync() {
	g.syncInternal()
}

func (g *ProxyGuard) syncInternal() bool {
	if g.st.IsExiting() {
		return false
	}

	g.mu.Lock()

	cfg := g.cfg.GetConfig()
	wantEnable := cfg.General.SystemProxy
	portStr, hasPort := cfg.EffectiveSystemProxyPortStr()

	if !wantEnable || g.st.GetPhase() != domain.PhaseRunning {
		g.cleanupRegistryProxyLocked(portStr)
		g.mu.Unlock()
		return false
	}

	if !hasPort {
		slog.Warn("系统代理已停用", "err", errNoProxyPort)
		g.disableInternalLocked()
		g.mu.Unlock()
		if g.onAlert != nil {
			g.onAlert("系统代理已停用", errNoProxyPort.Error())
		}
		return false
	}

	if err := sys.EnableSystemProxy(portStr); err != nil {
		g.mu.Unlock()
		slog.Error("同步系统代理失败", "err", err)
		return false
	}

	g.lastAppliedPort = portStr
	g.mu.Unlock()
	return true
}

func (g *ProxyGuard) cleanupRegistryProxyLocked(currentPortStr string) {
	targetPort := g.lastAppliedPort
	if targetPort == "" {
		targetPort = currentPortStr
	}

	if targetPort == "" {
		return
	}

	if err := sys.DisableSystemProxy(targetPort); err != nil {
		slog.Error("注销系统代理失败", "port", targetPort, "err", err)
	} else {
		g.lastAppliedPort = ""
	}
}

func (g *ProxyGuard) disableInternal() {
	if g.st.IsExiting() {
		return
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	g.disableInternalLocked()
}

func (g *ProxyGuard) disableInternalLocked() {
	cfg := g.cfg.GetConfig()
	if cfg.General.SystemProxy {
		g.cfg.Update(func(c *domain.TrayConfig) {
			c.General.SystemProxy = false
		})
	}

	portStr, _ := cfg.EffectiveSystemProxyPortStr()
	g.cleanupRegistryProxyLocked(portStr)
}

func (g *ProxyGuard) SafeShutdownCleanup() {
	g.mu.Lock()
	defer g.mu.Unlock()

	portStr, _ := g.cfg.GetConfig().EffectiveSystemProxyPortStr()
	g.cleanupRegistryProxyLocked(portStr)
}

func (g *ProxyGuard) HandleStatusChange(ctx context.Context, status sys.ProxyStatus) {
	if g.st.IsExiting() || g.st.GetPhase() != domain.PhaseRunning {
		return
	}
	cfg := g.cfg.GetConfig()
	if !cfg.General.SystemProxy {
		return
	}

	expectedPort, ok := cfg.EffectiveSystemProxyPortStr()
	if !ok {
		g.disableInternal()
		return
	}

	expectedServer := domain.LocalhostIP + ":" + expectedPort

	if status.Enabled {
		if status.Server != "" && !status.Matches(expectedServer) {
			slog.Warn("系统代理被外部接管", "server", status.Server, "expected", expectedServer)
			g.disableInternal()
			if g.onAlert != nil {
				g.onAlert("系统代理已变更", "设置被其他程序修改，已停止接管")
			}
		}
		return
	}

	if !g.checkingDisable.CompareAndSwap(false, true) {
		return
	}
	go g.reconcileExternalDisable(ctx, expectedServer)
}

func (g *ProxyGuard) isStateExpected(expectedServer string) bool {
	cur, err := sys.GetSystemProxy()
	return err == nil && cur.Enabled && cur.Matches(expectedServer)
}

func (g *ProxyGuard) reconcileExternalDisable(ctx context.Context, expectedServer string) {
	defer g.checkingDisable.Store(false)

	timer := time.NewTimer(proxyDisableDebounce)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	if g.st.IsExiting() || g.st.GetPhase() != domain.PhaseRunning || !g.cfg.GetConfig().General.SystemProxy {
		return
	}

	if g.isStateExpected(expectedServer) {
		return
	}

	slog.Info("系统代理已被外部关闭，同步状态")
	g.disableInternal()
	if g.onStateChange != nil {
		g.onStateChange()
	}
}
