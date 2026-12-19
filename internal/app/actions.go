package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
)

const (
	pendingRevealDelay = 500 * time.Millisecond
	pendingMinDisplay  = 300 * time.Millisecond
)

// ============================================================================
// 1. 核心调度基础设施 (Infrastructure, Runners & Notifiers)
// ============================================================================

func (a *Application) runExclusiveAction(ctx context.Context, action state.KernelAction, title string, task func() error) {
	a.runExclusive(ctx, action, title, "", task)
}

func (a *Application) runExclusiveProfileAction(ctx context.Context, action state.KernelAction, title, pendingProfile string, task func() error) {
	a.runExclusive(ctx, action, title, pendingProfile, task)
}

func (a *Application) runExclusive(ctx context.Context, action state.KernelAction, title, pendingProfile string, task func() error) {
	gen, ok := a.State.TryBeginProfileAction(action, pendingProfile)
	if !ok {
		slog.Debug("系统繁忙，忽略操作", "action", title, "holding", a.State.CurrentAction().String())
		a.Presenter.ForcePushUIState()
		a.notifyError(ctx, title, errSystemBusy)
		return
	}

	var pendingTimer *time.Timer
	if pendingProfile != "" {
		pendingTimer = time.AfterFunc(pendingRevealDelay, func() {
			if a.State.RevealPending(gen) {
				a.Presenter.ForcePushUIState()
			}
		})
	}

	a.Presenter.ForcePushUIState()

	go func() {
		defer func() {
			if pendingTimer != nil {
				pendingTimer.Stop()
			}
			a.State.EndAction()
			a.Presenter.ForcePushUIState()

			if r := recover(); r != nil {
				a.reportPanic(ctx, title, r)
			}
		}()

		err := task()
		if pendingTimer != nil {
			pendingTimer.Stop()
		}
		if err != nil {
			a.notifyError(ctx, title, err)
			return
		}

		if pendingTimer != nil {
			if revealedAt, shown := a.State.SealPending(gen); shown && !a.State.IsExiting() {
				if remain := pendingMinDisplay - time.Since(revealedAt); remain > 0 {
					time.Sleep(remain)
				}
			}
		}
	}()
}

func (a *Application) asyncRunError(ctx context.Context, title string, task func() error, logAttrs ...any) {
	go func() {
		defer a.Presenter.ForcePushUIState()

		defer func() {
			if r := recover(); r != nil {
				a.reportPanic(ctx, title, r)
			}
		}()

		if err := task(); err != nil {
			a.notifyError(ctx, title, err, logAttrs...)
		}
	}()
}

func (a *Application) elevateAndRestart(commit func(), rollback func()) error {
	commit()

	if !sys.IsAdmin() {
		restartingArg := fmt.Sprintf("--restarting=%d", os.Getpid())
		if err := sys.RunAsAdmin(a.Cfg.ExePath(), a.Cfg.BaseDir(), restartingArg); err != nil {
			rollback()
			if sys.IsUserCancelled(err) {
				return nil
			}
			return err
		}
		a.ExitForRestart()
		return nil
	}

	rollback()
	return nil
}

// ============================================================================
// 2. 指令路由中心 (Command Dispatcher Router)
// ============================================================================

func (a *Application) handleUICommand(ctx context.Context, cmd domain.UICommand) {
	ctx = withActionOrigin(ctx, cmd.Origin)

	switch cmd.Action {

	// --- 订阅与配置管理 (Domain: ProfileHub in actions_profile.go) ---
	case domain.ActionOpenProfileManager:
		a.handleOpenProfileManager(ctx, cmd)
	case domain.ActionRequestAddProfile:
		a.handleRequestAddProfile(ctx, cmd)
	case domain.ActionEditProfileInfo:
		a.handleEditProfileInfo(ctx, cmd)
	case domain.ActionUpdateRemoteProfile:
		a.handleUpdateRemoteProfile(ctx, cmd)
	case domain.ActionUpdateAllRemoteProfiles:
		a.handleUpdateAllRemoteProfiles(ctx, cmd)
	case domain.ActionSwitchProfile:
		a.handleSwitchProfile(ctx, cmd)
	case domain.ActionRemoveProfile:
		a.handleRemoveProfile(ctx, cmd)
	case domain.ActionMoveProfileUp:
		a.handleMoveProfileUp(ctx, cmd)
	case domain.ActionMoveProfileDown:
		a.handleMoveProfileDown(ctx, cmd)
	case domain.ActionOpenConfigFile:
		a.handleOpenConfigFile(ctx, cmd)
	case domain.ActionEditCurrentConfig:
		a.handleEditCurrentConfig(ctx, cmd)

	// --- 系统代理与网络调优 (Domain: ProxyGuard & Tuner in actions_network.go) ---
	case domain.ActionToggleProxy:
		a.handleToggleProxy(ctx, cmd)
	case domain.ActionToggleTun:
		a.handleToggleTun(ctx, cmd)
	case domain.ActionSwitchMode:
		a.handleSwitchMode(ctx, cmd)
	case domain.ActionToggleAllowLan:
		a.handleToggleAllowLan(ctx, cmd)
	case domain.ActionRequestEditPort:
		a.handleRequestEditPort(ctx, cmd)

	// --- Web 面板管理 (Domain: Panel in actions_webui.go) ---
	case domain.ActionOpenWebUI:
		a.handleOpenWebUI(ctx, cmd)
	case domain.ActionRequestEditController:
		a.handleRequestEditController(ctx, cmd)
	case domain.ActionSetWebOpenMode:
		a.handleSetWebOpenMode(ctx, cmd)
	case domain.ActionToggleRemoteWebUI:
		a.handleToggleRemoteWebUI(ctx, cmd)
	case domain.ActionCopyWebUIPassword:
		a.handleCopyWebUIPassword(ctx, cmd)
	case domain.ActionClearWebUICache:
		a.handleClearWebUICache(ctx, cmd)

	// --- 系统与生命周期 (Domain: Sys & Lifecycle in actions_runtime.go) ---
	case domain.ActionReloadConfig:
		a.handleReloadConfig(ctx, cmd)
	case domain.ActionRestartKernel:
		a.handleRestartKernel(ctx, cmd)
	case domain.ActionOpenBaseDir:
		a.handleOpenBaseDir(ctx, cmd)
	case domain.ActionOpenAppConfig:
		a.handleOpenAppConfig(ctx, cmd)
    case domain.ActionCreateDesktopShortcut:
		a.handleCreateDesktopShortcut(ctx, cmd)
	case domain.ActionToggleAutoStart:
		a.handleToggleAutoStart(ctx, cmd)
	case domain.ActionToggleRunAsAdmin:
		a.handleToggleRunAsAdmin(ctx, cmd)
	case domain.ActionExitApp:
		a.handleExitApp(ctx, cmd)

	default:
		slog.Warn("未识别的 UI 指令", "action", cmd.Action)
	}
}
