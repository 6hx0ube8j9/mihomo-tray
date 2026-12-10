package app

import (
	"log/slog"
	"sync"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/webui"
)

type webUIPendingAction uint8

const (
	webUIPendingNone webUIPendingAction = iota
	webUIPendingReload
	webUIPendingSync
)

type WebUIService struct {
	cfg     *config.Manager
	st      *state.RuntimeState
	coreMgr *webui.Manager

	pendingMu        sync.Mutex
	pending          webUIPendingAction
	pendingForceSync func()
}

func NewWebUIService(cfg *config.Manager, st *state.RuntimeState, coreMgr *webui.Manager) *WebUIService {
	return &WebUIService{
		cfg:     cfg,
		st:      st,
		coreMgr: coreMgr,
	}
}

func (s *WebUIService) Open(forceSync func(), onReady func()) error {
	if s.st.GetPhase() != state.PhaseRunning {
		if onReady != nil {
			onReady()
		}
		return errKernelNotReady
	}

	if forceSync != nil {
		forceSync()
	}

	return s.coreMgr.Launch(s.buildConfig(), onReady)
}

func (s *WebUIService) buildConfig() webui.Config {
	cfg := s.cfg.GetConfig()
	ctrl := cfg.ControllerSettings()
	proxyPort, _ := cfg.EffectiveSystemProxyPortStr()

	return webui.Config{
		APIAddr:              ctrl.Addr,
		Secret:               ctrl.Secret,
		ProxyPort:            proxyPort,
		BaseDir:              s.cfg.BaseDir(),
		UIName:               cfg.Config.ExternalUIName,
		WebOpenMode:          ctrl.WebOpenMode,
		RemoteWebUI:          ctrl.RemoteWebUI,
		RemoteWebUIURL:       ctrl.RemoteWebUIURL,
		CustomBrowserEnabled: ctrl.CustomBrowserEnabled,
		CustomBrowserPath:    ctrl.CustomBrowserPath,
		IsDark:               s.st.GetSystemTheme().IsDark(),
	}
}

func (s *WebUIService) ReloadIfActive() {
	if !s.coreMgr.IsActive() {
		return
	}
	s.schedulePending(webUIPendingReload, nil)
}

func (s *WebUIService) SyncIfActive(forceSync func()) {
	if !s.coreMgr.IsActive() {
		return
	}
	s.schedulePending(webUIPendingSync, forceSync)
}

func (s *WebUIService) ReconcileProxyIfActive() {
	if s.st.IsExiting() || s.st.GetPhase() != state.PhaseRunning || !s.coreMgr.IsActive() {
		return
	}
	s.runAsync(func() {
		if err := s.coreMgr.ReconcileProxy(s.buildConfig()); err != nil && !s.st.IsExiting() {
			slog.Warn("同步 Web 面板代理失败", "err", err)
		}
	})
}

func (s *WebUIService) OnKernelReady() {
	s.coreMgr.InvalidateSetup()

	s.pendingMu.Lock()
	action := s.pending
	forceSync := s.pendingForceSync
	s.pending = webUIPendingNone
	s.pendingForceSync = nil
	s.pendingMu.Unlock()

	if action == webUIPendingNone || s.st.IsExiting() {
		return
	}
	s.executeAsync(action, forceSync)
}

func (s *WebUIService) CancelPending() {
	s.pendingMu.Lock()
	s.pending = webUIPendingNone
	s.pendingForceSync = nil
	s.pendingMu.Unlock()
}

func (s *WebUIService) schedulePending(action webUIPendingAction, forceSync func()) {
	s.pendingMu.Lock()
	if s.st.IsExiting() {
		s.pending = webUIPendingNone
		s.pendingForceSync = nil
		s.pendingMu.Unlock()
		return
	}

	if s.st.GetPhase() == state.PhaseRunning {
		s.pending = webUIPendingNone
		s.pendingForceSync = nil
		s.pendingMu.Unlock()
		s.executeAsync(action, forceSync)
		return
	}

	if action == webUIPendingReload && s.pending == webUIPendingSync {
		s.pendingMu.Unlock()
		return
	}

	s.pending = action
	s.pendingForceSync = forceSync
	s.pendingMu.Unlock()
}

func (s *WebUIService) runAsync(fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("Web 面板异步操作异常", "panic", r)
			}
		}()

		if s.st.IsExiting() || s.st.GetPhase() != state.PhaseRunning || !s.coreMgr.IsActive() {
			return
		}

		fn()
	}()
}

func (s *WebUIService) executeAsync(action webUIPendingAction, forceSync func()) {
	s.runAsync(func() {
		switch action {
		case webUIPendingReload:
			if err := s.coreMgr.Reload(s.buildConfig()); err != nil {
				slog.Warn("刷新 Web 面板失败", "err", err)
			}
		case webUIPendingSync:
			if forceSync != nil {
				forceSync()
			}
			if err := s.coreMgr.Sync(s.buildConfig()); err != nil && !s.st.IsExiting() {
				slog.Warn("同步 Web 面板失败", "err", err)
			}
		}
	})
}

func (s *WebUIService) IsActive() bool {
	return s.coreMgr.IsActive()
}

func (s *WebUIService) ClearCache() error {
	return s.coreMgr.ClearCache(s.cfg.BaseDir())
}