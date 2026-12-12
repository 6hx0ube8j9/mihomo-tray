package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/core"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
	"mihomo-tray/internal/webui"
)

const (
	pollActiveInterval = 3 * time.Second
	pollIdleInterval   = 10 * time.Second
	pollIdleThreshold  = 30 * time.Second
)

type Application struct {
	Cfg    *config.Manager
	State  *state.RuntimeState
	Kernel *core.KernelManager
	API    *core.APIClient
	WebUI  *webui.Manager
	ui     UIPort

	ProxyGuard     *ProxyGuard
	Probe          *KernelProbe
	ProfileHub     *ProfileHub
	ProfileUpdater *ProfileUpdater
	KernelDeployer *KernelDeployer
	KernelTuner    *KernelTuner
	WebUIService   *WebUIService
	Presenter      *Presenter

	kernelEventCh   chan core.KernelEvent
	tunEventCh      chan struct{}
	proxyStatusCh   chan sys.ProxyStatus
	themeEventCh    chan bool
	apiPollCh       chan struct{}
	UICommandCh     chan domain.UICommand
	UIStateNotifyCh chan struct{}

	shutdownOnce sync.Once
}

func NewApplication(cm *config.Manager, st *state.RuntimeState) *Application {
	api := core.NewAPIClient(domain.IPCNamedPipe)
	kernel := core.NewKernelManager(cm.BaseDir(), api)

	app := &Application{
		Cfg:    cm,
		State:  st,
		Kernel: kernel,
		API:    api,
		WebUI: webui.NewManager(func() string {
			port, _ := cm.GetConfig().EffectiveSystemProxyPortStr()
			return port
		}),
		kernelEventCh:   make(chan core.KernelEvent, 10),
		tunEventCh:      make(chan struct{}, 1),
		proxyStatusCh:   make(chan sys.ProxyStatus, 5),
		themeEventCh:    make(chan bool, 1),
		apiPollCh:       make(chan struct{}, 1),
		UICommandCh:     make(chan domain.UICommand, 10),
		UIStateNotifyCh: make(chan struct{}, 1),
	}

	isDark := sys.IsDarkMode()
	st.SetSystemTheme(domain.ThemeFromBool(isDark))

	app.Presenter = NewPresenter(cm, st, app.UIStateNotifyCh)
	app.ProxyGuard = NewProxyGuard(cm, st, func() {
		app.showNotice("系统代理", "设置被其他程序修改，已停止接管")
	}, app.Presenter.PushUIState)

	app.KernelDeployer = NewKernelDeployer(cm, st, kernel, api)
	app.ProfileHub = NewProfileHub(cm, st, app.Presenter.ForcePushUIState, func() string {
		if !app.KernelDeployer.IsKernelRunning() || app.Cfg.GetActivePath() == "" {
			return ""
		}
		cfg := app.Cfg.GetConfig()
		if cfg.Config.Mode == domain.ModeDirect {
			return ""
		}
		port, _ := cfg.EffectiveSystemProxyPortStr()
		return port
	})

	app.ProfileUpdater = NewProfileUpdater(cm, st, app.ProfileHub, app.silentReloadActiveProfile)
	app.Probe = NewKernelProbe(cm, st, api)
	app.KernelTuner = NewKernelTuner(cm, st, api, app.ForceSyncAPI)
	app.WebUIService = NewWebUIService(cm, st, app.WebUI)

	return app
}

func (a *Application) SetUIPort(ui UIPort) {
	a.ui = ui
}

func (a *Application) Bootstrap(ctx context.Context) {
	core.CleanupTempCheckFiles(a.Cfg.BaseDir())
	a.KernelTuner.ReconcilePrivilege()

	if err := a.ProfileHub.EnsureActiveValid(ctx); err != nil {
		slog.Error("启动配置失效，已回退空配置", "err", err)
		a.FallbackToEmpty(ctx, "")
	} else if err := a.KernelDeployer.PrepareBootConfig(); err != nil {
		slog.Error("启动配置准备失败，已回退空配置", "err", err)
		a.FallbackToEmpty(ctx, "")
	}

	if a.Cfg.GetConfig().Config.Tun.Enable {
		a.State.SetTunRequestedTime(time.Now())
	}

	a.ProxyGuard.Sync()
	a.Presenter.PushUIState()

	go a.Kernel.RunDaemon(ctx, a.kernelEventCh)
	go sys.WatchNetworkInterfaces(ctx, a.tunEventCh)
	go sys.WatchSystemProxy(ctx, a.proxyStatusCh)
	go sys.WatchSystemTheme(ctx, a.themeEventCh)
	go a.eventLoop(ctx)
}

func (a *Application) ForceSyncAPI() {
	select {
	case a.apiPollCh <- struct{}{}:
	default:
	}
}

func (a *Application) FallbackToEmpty(ctx context.Context, reason string) {
	if reason != "" {
		slog.Info("已回退空配置", "reason", reason)
	}

	a.Cfg.Update(func(c *domain.TrayConfig) {
		c.Profiles.Active = ""
		c.General.SystemProxy = false
		c.Config.Tun.Enable = false
	})
	a.State.ClearTunStarting()
	a.State.ClearTunLost()
	a.State.SetTunAlive(false)

	if a.KernelDeployer.IsKernelRunning() {
		_ = a.KernelDeployer.DeployAndApply(ctx, "", "回退空配置", nil)
	} else {
		_ = a.KernelDeployer.WriteMinimalConfig()
	}

	a.ProxyGuard.Sync()
	a.WebUIService.ReloadIfActive()
	a.Presenter.PushUIState()
}

func (a *Application) ExitForRestart() {
	slog.Info("提权交接，退出当前实例")
	a.State.ForceExitPhase()

	if a.ui == nil {
		a.SafeShutdown(nil)
		os.Exit(0)
		return
	}

	a.ui.Exit()
}

func (a *Application) SafeShutdown(cancel context.CancelFunc) {
	a.shutdownOnce.Do(func() {
		a.State.ForceExitPhase()
		a.WebUIService.CancelPending()
		a.WebUI.Cleanup()
		a.ProxyGuard.SafeShutdownCleanup()

		if cancel != nil {
			cancel()
		}

		a.Kernel.Close()
		slog.Info("应用已退出")
	})
}

func (a *Application) eventLoop(ctx context.Context) {
	currentInterval := pollActiveInterval
	ticker := time.NewTicker(currentInterval)
	defer ticker.Stop()

	subTicker := time.NewTicker(10 * time.Minute)
	defer subTicker.Stop()

	lastUserAction := time.Now()

	tryPollAPI := func() {
		res := a.Probe.PollStatus(ctx)

		if res.TunRollback || res.Diff.HasChanges() {
			if action, gen := a.State.ActionSnapshot(); action != state.ActionNone || gen != res.ActionGen {
				return
			}
			a.Cfg.Update(func(c *domain.TrayConfig) {
				if res.Diff.HasChanges() {
					res.Diff.Apply(c)
				}
				if res.TunRollback {
					c.Config.Tun.Enable = false
				}
			})
		}

		if res.TunRollback {
			slog.Error("TUN 已回滚关闭", "reason", res.RollbackReason)
			a.State.ClearTunStarting()
			a.State.ClearTunLost()
			a.showNotice("TUN 模式已关闭", res.RollbackReason)
		}

		if res.PortChanged && a.Cfg.GetConfig().General.SystemProxy {
			a.ProxyGuard.Sync()
		}

		if res.Changed {
			a.Presenter.PushUIState()
		}
	}

	adjustPollInterval := func(forceReset bool) {
		targetInterval := pollIdleInterval
		if time.Since(lastUserAction) < pollIdleThreshold ||
			a.State.IsTunStarting() ||
			a.State.IsTunDropDebouncing() ||
			a.WebUI.IsActive() {
			targetInterval = pollActiveInterval
		}

		if forceReset || targetInterval != currentInterval {
			currentInterval = targetInterval
			ticker.Reset(currentInterval)
		}
	}

	for {
		select {
		case isDark := <-a.themeEventCh:
			a.State.SetSystemTheme(domain.ThemeFromBool(isDark))
			a.Presenter.PushUIState()
			a.WebUI.UpdateTheme(isDark)

		case <-ctx.Done():
			return

        case cmd := <-a.UICommandCh:
			lastUserAction = time.Now()
			adjustPollInterval(false)
			a.handleUICommand(ctx, cmd)

		case event := <-a.kernelEventCh:
			switch event.Type {
			case core.EventKernelReady:
				slog.Info("内核已就绪")
				a.KernelDeployer.ClearRestartOrigin()
				a.State.SetPhase(state.PhaseRunning)
				if a.Cfg.GetConfig().Config.Tun.Enable {
					a.State.SetTunRequestedTime(time.Now())
				}
				a.ProxyGuard.Sync()

				a.ForceSyncAPI()
				a.Presenter.ForcePushUIState()
				a.WebUIService.OnKernelReady()
				continue

			case core.EventKernelStopped:
				slog.Info("内核已停止")
				a.State.SetPhase(state.PhaseInitializing)
				a.ProxyGuard.Sync()

			case core.EventKernelCrashed:
				a.State.SetPhase(state.PhaseInitializing)
				a.ProxyGuard.Sync()

			case core.EventKernelHalted:
				origin := a.KernelDeployer.LastRestartOrigin()
				a.KernelDeployer.ClearRestartOrigin()
				a.State.SetPhase(state.PhaseInitializing)
				a.ProxyGuard.Sync()
				a.WebUIService.CancelPending()
				if origin != domain.OriginSystem && event.Err != nil && !a.State.IsExiting() && !errors.Is(event.Err, context.Canceled) {
					a.showError(withActionOrigin(ctx, origin), "启动内核", userFacingMessage(event.Err))
				}
			}
			a.Presenter.PushUIState()

		case <-a.tunEventCh:
			if !a.State.IsExiting() && !a.State.IsActionBusy() && a.State.GetPhase() == state.PhaseRunning {
				a.ForceSyncAPI()
			}

		case status := <-a.proxyStatusCh:
			a.ProxyGuard.HandleStatusChange(ctx, status)

		case <-ticker.C:
			tryPollAPI()
			adjustPollInterval(false)

		case <-a.apiPollCh:
			tryPollAPI()
			adjustPollInterval(true)

		case <-subTicker.C:
			a.ProfileUpdater.Trigger(ctx)
		}
	}
}

func (a *Application) silentReloadActiveProfile(ctx context.Context, targetRelPath string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("后台重载异常", "path", targetRelPath, "panic", r)
		}
	}()

	if a.State.IsExiting() || ctx.Err() != nil || a.Cfg.GetActivePath() != targetRelPath {
		return
	}
	if !a.KernelDeployer.IsKernelRunning() {
		slog.Debug("内核未就绪，跳过后台重载", "path", targetRelPath)
		return
	}

	if !a.State.TryBeginAction(state.ActionReload) {
		slog.Debug("系统繁忙，跳过后台重载", "path", targetRelPath)
		return
	}

	a.Presenter.ForcePushUIState()
	defer func() {
		a.State.EndAction()
		a.Presenter.ForcePushUIState()
	}()

	if a.State.IsExiting() || ctx.Err() != nil || a.Cfg.GetActivePath() != targetRelPath {
		return
	}
	if !a.KernelDeployer.IsKernelRunning() {
		slog.Debug("内核未就绪，跳过后台重载", "path", targetRelPath)
		return
	}

	if err := a.KernelDeployer.ReloadConfig(ctx); err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return
		}
		slog.Error("后台重载失败", "path", targetRelPath, "err", err)
		return
	}

	a.ProxyGuard.Sync()
	a.ForceSyncAPI()
	a.WebUIService.ReloadIfActive()
}
