package app

import (
	"context"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/fsutil"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
	"mihomo-tray/internal/webui"
)

// ============================================================================
// Web 面板管理指令分发 (Domain: Panel Actions)
// ============================================================================

func (a *Application) handleOpenWebUI(ctx context.Context, cmd domain.UICommand) {
	a.asyncRunError(ctx, "打开面板", func() error {
		return a.WebUIService.Open(a.ForceSyncAPI, cmd.OnDone)
	})
}

func (a *Application) handleRequestEditController(ctx context.Context, _ domain.UICommand) {
	go func() {
		if a.ui == nil {
			return
		}

		initial := a.Cfg.GetConfig().ControllerSettings()
		next, ok := a.ui.ShowControllerEditor(actionOriginFrom(ctx), initial)
		if !ok {
			return
		}

		next.WebOpenMode = domain.NormalizeWebOpenMode(next.WebOpenMode)
		next.CustomBrowserPath = fsutil.ToPortablePath(next.CustomBrowserPath, a.Cfg.BaseDir())

		applyAppPrefs := func(c *domain.TrayConfig) {
			c.General.RemoteWebUI = next.RemoteWebUI
			c.General.RemoteWebUIURL = next.RemoteWebUIURL
			c.General.WebOpenMode = next.WebOpenMode
			c.General.CustomBrowserEnabled = next.CustomBrowserEnabled
			c.General.CustomBrowserPath = next.CustomBrowserPath
		}

		cur := a.Cfg.GetConfig().ControllerSettings()
		coreChanged := (cur.Addr != next.Addr) || (cur.Secret != next.Secret)
		appChanged := (cur.RemoteWebUI != next.RemoteWebUI) ||
			(cur.RemoteWebUIURL != next.RemoteWebUIURL) ||
			(cur.WebOpenMode != next.WebOpenMode) ||
			(cur.CustomBrowserEnabled != next.CustomBrowserEnabled) ||
			(cur.CustomBrowserPath != next.CustomBrowserPath)

		if !coreChanged && !appChanged {
			return
		}

		if !coreChanged {
			a.Cfg.Update(applyAppPrefs)
			a.Presenter.ForcePushUIState()
			a.WebUIService.ReopenIfActive(a.ForceSyncAPI)
			return
		}

		a.runExclusiveAction(ctx, state.ActionRestart, "面板设置", func() error {
			prev := a.Cfg.GetConfig().ControllerSettings()
			needRestart := (prev.Addr != next.Addr) || (prev.Secret != next.Secret)

			a.Cfg.Update(func(c *domain.TrayConfig) {
				if needRestart {
					c.Config.ExternalController = next.Addr
					c.Config.Secret = next.Secret
				}
				applyAppPrefs(c)
			})

			if needRestart {
				if err := a.KernelDeployer.RestartKernel(ctx); err != nil {
					a.Cfg.Update(func(c *domain.TrayConfig) {
						c.Config.ExternalController = prev.Addr
						c.Config.Secret = prev.Secret
					})
					return err
				}
			}

			a.WebUIService.ReopenIfActive(a.ForceSyncAPI)
			return nil
		})
	}()
}

func (a *Application) handleSetWebOpenMode(_ context.Context, cmd domain.UICommand) {
	targetMode := domain.NormalizeWebOpenMode(cmd.Payload)
	changed := a.Cfg.TryUpdate(func(c *domain.TrayConfig) bool {
		if c.General.WebOpenMode == targetMode {
			return false
		}
		c.General.WebOpenMode = targetMode
		return true
	})
	if !changed {
		return
	}

	a.Presenter.ForcePushUIState()
	a.WebUIService.ReopenIfActive(a.ForceSyncAPI)
}

func (a *Application) handleToggleRemoteWebUI(_ context.Context, cmd domain.UICommand) {
	b := (cmd.Payload == "true")
	changed := a.Cfg.TryUpdate(func(c *domain.TrayConfig) bool {
		if c.General.RemoteWebUI == b {
			return false
		}
		c.General.RemoteWebUI = b
		return true
	})
	if !changed {
		return
	}

	a.Presenter.ForcePushUIState()
	a.WebUIService.ReopenIfActive(a.ForceSyncAPI)
}

func (a *Application) handleCopyWebUIPassword(ctx context.Context, _ domain.UICommand) {
	secret := a.Cfg.GetConfig().Config.Secret
	if secret == "" {
		a.showNotice("复制密码", "当前未设置密码")
		return
	}

	if err := sys.WriteToClipboard(secret); err != nil {
		a.notifyError(ctx, "复制密码", err)
		return
	}

	a.showNotice("复制密码", "密码已复制到剪贴板")
}

func (a *Application) handleClearWebUICache(ctx context.Context, _ domain.UICommand) {
 	go func() {
 		if a.ui == nil {
 			return
 		}
		
		if a.WebUIService.IsActive() {
			a.notifyError(ctx, "清理缓存", webui.ErrPanelBusy)
			return
		}

		if !a.ui.ShowConfirm(actionOriginFrom(ctx), "清理缓存", "确定清空 Web 面板缓存？") {
			return
		}

		if err := a.WebUIService.ClearCache(); err != nil {
			a.notifyError(ctx, "清理缓存", err)
			return
		}

		a.showNotice("清理缓存", "Web 面板缓存已清空")
	}()
}
