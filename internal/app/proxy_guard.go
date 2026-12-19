package app

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
)

const (
	proxyChangeDebounce = 500 * time.Millisecond
	proxyHealCooldown   = 15 * time.Second
)

type ProxyGuard struct {
 	cfg              *config.Manager
 	st               *state.RuntimeState
	onExternalChange func()
 	onStateChange    func()

	mu              sync.Mutex
	lastAppliedPort string
	lastAutoHeal    time.Time
	reconciling     atomic.Bool
}

func NewProxyGuard(cfg *config.Manager, st *state.RuntimeState, onExternalChange func(), onStateChange func()) *ProxyGuard {
 	return &ProxyGuard{
 		cfg:              cfg,
 		st:               st,
		onExternalChange: onExternalChange,
 		onStateChange:    onStateChange,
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

	if g.st.GetPhase() != state.PhaseRunning {
		return errKernelNotReady
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	portStr, hasPort := g.cfg.GetConfig().EffectiveSystemProxyPortStr()
	if !hasPort {
		return errNoProxyPort
	}

	if err := sys.EnableSystemProxy(portStr); err != nil {
		return err
	}

	g.cfg.Update(func(c *domain.TrayConfig) {
		c.General.SystemProxy = true
	})
	g.lastAppliedPort = portStr
	g.lastAutoHeal = time.Time{}
	return nil
}

func (g *ProxyGuard) Sync() {
	if g.st.IsExiting() {
		return
	}

	g.mu.Lock()

	cfg := g.cfg.GetConfig()
	portStr, hasPort := cfg.EffectiveSystemProxyPortStr()

	if !cfg.General.SystemProxy || g.st.GetPhase() != state.PhaseRunning {
		g.cleanupRegistryProxyLocked(portStr)
		g.mu.Unlock()
		return
	}

	if !hasPort {
		slog.Warn("系统代理端口无效，已停用")
		g.disableInternalLocked()
		g.mu.Unlock()
		if g.onStateChange != nil {
			g.onStateChange()
		}
		return
	}

	if g.lastAppliedPort == portStr {
		expectedServer := domain.LocalhostIP + ":" + portStr
		if cur, err := sys.GetSystemProxy(); err == nil && cur.Enabled && cur.Matches(expectedServer) {
			g.lastAutoHeal = time.Time{}
			g.mu.Unlock()
			return
		}
	}

	if err := sys.EnableSystemProxy(portStr); err != nil {
		g.mu.Unlock()
		slog.Error("同步系统代理失败", "err", err)
		return
	}

	g.lastAppliedPort = portStr
	g.lastAutoHeal = time.Time{}
	g.mu.Unlock()
}

func (g *ProxyGuard) SafeShutdownCleanup() {
	g.mu.Lock()
	defer g.mu.Unlock()

	portStr, _ := g.cfg.GetConfig().EffectiveSystemProxyPortStr()
	g.cleanupRegistryProxyLocked(portStr)
}

func (g *ProxyGuard) HandleStatusChange(ctx context.Context, _ sys.ProxyStatus) {
	if g.st.IsExiting() || g.st.GetPhase() != state.PhaseRunning || !g.cfg.GetConfig().General.SystemProxy {
		return
	}
	if !g.reconciling.CompareAndSwap(false, true) {
		return
	}
	go g.reconcileExternalChange(ctx)
}

func (g *ProxyGuard) reconcileExternalChange(ctx context.Context) {
	defer g.reconciling.Store(false)

	timer := time.NewTimer(proxyChangeDebounce)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	var externalChanged bool
	var stateChanged bool

	g.mu.Lock()
	if !g.st.IsExiting() && g.st.GetPhase() == state.PhaseRunning {
		cfg := g.cfg.GetConfig()
		if cfg.General.SystemProxy {
			portStr, hasPort := cfg.EffectiveSystemProxyPortStr()
			if !hasPort {
				g.disableInternalLocked()
				stateChanged = true
			} else if cur, err := sys.GetSystemProxy(); err == nil {
				expectedServer := domain.LocalhostIP + ":" + portStr
				switch {
				case cur.Enabled && strings.TrimSpace(cur.Server) != "":
					if !cur.Matches(expectedServer) {
						slog.Warn("系统代理被外部修改", "server", cur.Server)
						g.disableInternalLocked()
						externalChanged = true
						stateChanged = true
					}
				case g.lastAutoHeal.IsZero() || time.Since(g.lastAutoHeal) >= proxyHealCooldown:
					if err := sys.EnableSystemProxy(portStr); err == nil {
						g.lastAppliedPort = portStr
						g.lastAutoHeal = time.Now()
						slog.Info("已恢复系统代理")
					} else {
						slog.Error("恢复系统代理失败", "err", err)
						g.disableInternalLocked()
						stateChanged = true
					}
				default:
					slog.Info("系统代理已被外部关闭")
					g.disableInternalLocked()
					stateChanged = true
				}
			}
		}
	}
	g.mu.Unlock()

	if stateChanged && g.onStateChange != nil {
		g.onStateChange()
	}
	if externalChanged && g.onExternalChange != nil {
		g.onExternalChange()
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

	g.lastAutoHeal = time.Time{}
	portStr, _ := cfg.EffectiveSystemProxyPortStr()
	g.cleanupRegistryProxyLocked(portStr)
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
		slog.Error("清理系统代理失败", "err", err)
	} else {
		g.lastAppliedPort = ""
	}
}
