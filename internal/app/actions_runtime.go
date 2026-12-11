package app

import (
	"context"
	"path/filepath"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/logger"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
)

// ============================================================================
// 系统与生命周期指令分发 (Domain: Sys & Lifecycle Actions)
// ============================================================================

func (a *Application) syncDiskConfigAndPrivilege() (needSyncWebUI bool, err error) {
	prevCfg := a.Cfg.GetConfig()
	prevCtrl := prevCfg.ControllerSettings()
	prevUI := prevCfg.Config.ExternalUIName

	if err := a.Cfg.ReloadFromDisk(); err != nil {
		return false, err
	}

	nextCfg := a.Cfg.GetConfig()
	logger.SyncLogLevel(nextCfg.General.AppLogLevel)
	a.KernelTuner.ReconcilePrivilege()

	return prevCtrl != nextCfg.ControllerSettings() || prevUI != nextCfg.Config.ExternalUIName, nil
}

func (a *Application) handleReloadConfig(ctx context.Context, _ domain.UICommand) {
	a.runExclusiveProfileAction(ctx, state.ActionReload, "重载配置", a.Cfg.GetActivePath(), func() error {
		needSync, err := a.syncDiskConfigAndPrivilege()
		if err != nil {
			return err
		}

		if err := a.KernelDeployer.ReloadConfig(ctx); err != nil {
			return err
		}

		a.ProxyGuard.Sync()
		if needSync {
			a.WebUIService.SyncIfActive(a.ForceSyncAPI)
		} else {
			a.ForceSyncAPI()
			a.WebUIService.ReloadIfActive()
		}
		return nil
	})
}

func (a *Application) handleRestartKernel(ctx context.Context, _ domain.UICommand) {
	a.runExclusiveAction(ctx, state.ActionRestart, "重启内核", func() error {
		needSync, err := a.syncDiskConfigAndPrivilege()
		if err != nil {
			return err
		}

		if err := a.KernelDeployer.RestartKernel(ctx); err != nil {
			return err
		}

		if needSync {
			a.WebUIService.SyncIfActive(a.ForceSyncAPI)
		} else {
			a.WebUIService.ReloadIfActive()
		}
		return nil
	})
}

func (a *Application) handleOpenBaseDir(ctx context.Context, _ domain.UICommand) {
	a.asyncRunError(ctx, "打开主目录", func() error {
		return sys.ExecuteSystemCommand(a.Cfg.BaseDir())
	})
}

func (a *Application) handleOpenAppConfig(ctx context.Context, _ domain.UICommand) {
	a.asyncRunError(ctx, "打开程序配置", func() error {
		jsonPath := filepath.Join(a.Cfg.BaseDir(), domain.AppConfigName)
		return sys.ExecuteSystemCommand(jsonPath)
	})
}

func (a *Application) handleCreateDesktopShortcut(ctx context.Context, _ domain.UICommand) {
	go func() {
		if a.ui == nil {
			return
		}

		if !a.ui.ShowConfirm(actionOriginFrom(ctx), "桌面快捷方式", "确定要创建桌面快捷方式吗？") {
			return
		}

		if err := sys.CreateDesktopShortcut(domain.AppName, a.Cfg.ExePath(), a.Cfg.BaseDir()); err != nil {
			a.notifyError(ctx, "桌面快捷方式", err)
		}
	}()
}

func (a *Application) handleToggleAutoStart(ctx context.Context, cmd domain.UICommand) {
	enable := cmd.Payload == "true"
	if sys.IsAdmin() {
		a.asyncRunError(ctx, "开机自启", func() error {
			if err := sys.ToggleAutoStart(domain.AppTaskName, a.Cfg.ExePath(), a.Cfg.BaseDir(), enable); err != nil {
				return err
			}
			a.Cfg.Update(func(c *domain.TrayConfig) {
				c.General.Autostart = enable
			})
			return nil
		})
		return
	}

	a.runExclusiveAction(ctx, state.ActionRestart, "开机自启", func() error {
		original := a.Cfg.GetConfig().General.Autostart
		if original == enable {
			return nil
		}

		return a.elevateAndRestart(func() {
			a.Cfg.Update(func(c *domain.TrayConfig) {
				c.General.Autostart = enable
			})
		}, func() {
			a.Cfg.Update(func(c *domain.TrayConfig) {
				c.General.Autostart = original
			})
		})
	})
}

func (a *Application) handleToggleRunAsAdmin(ctx context.Context, cmd domain.UICommand) {
	enable := cmd.Payload == "true"
	if !enable || sys.IsAdmin() {
		a.asyncRunError(ctx, "管理员模式", func() error {
			a.Cfg.Update(func(c *domain.TrayConfig) {
				c.General.RunAsAdmin = enable
			})
			return nil
		})
		return
	}

	a.runExclusiveAction(ctx, state.ActionRestart, "管理员模式", func() error {
		if a.Cfg.GetConfig().General.RunAsAdmin {
			return nil
		}

		return a.elevateAndRestart(func() {
			a.Cfg.Update(func(c *domain.TrayConfig) {
				c.General.RunAsAdmin = true
			})
		}, func() {
			a.Cfg.Update(func(c *domain.TrayConfig) {
				c.General.RunAsAdmin = false
			})
		})
	})
}

func (a *Application) handleExitApp(_ context.Context, _ domain.UICommand) {
	if a.ui != nil {
		a.ui.Exit()
	}
}
