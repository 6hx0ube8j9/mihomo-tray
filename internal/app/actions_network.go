package app

import (
	"context"
	"time"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
)

// ============================================================================
// 系统代理与网络调优指令分发 (Domain: ProxyGuard & Tuner Actions)
// ============================================================================

func (a *Application) handleToggleProxy(ctx context.Context, cmd domain.UICommand) {
	enable := cmd.Payload == "true"
	title := "开启代理"
	if !enable {
		title = "关闭代理"
	}

	a.asyncRunError(ctx, title, func() error {
		return a.ProxyGuard.SetProxy(enable)
	})
}

func (a *Application) handleToggleTun(ctx context.Context, cmd domain.UICommand) {
	enable := cmd.Payload == "true"
	
	if enable && !sys.IsAdmin() {
		a.runExclusiveAction(ctx, state.ActionRestart, "TUN 模式", func() error {
			if a.Cfg.GetConfig().Config.Tun.Enable {
				return nil
			}
			if err := a.KernelTuner.ValidateEnableTun(); err != nil {
				return err
			}

			return a.elevateAndRestart(func() {
				a.Cfg.Update(func(c *domain.TrayConfig) {
					c.Config.Tun.Enable = true
				})
				a.State.SetTunRequestedTime(time.Now())
			}, func() {
				a.Cfg.Update(func(c *domain.TrayConfig) {
					c.Config.Tun.Enable = false
				})
				a.State.ClearTunStarting()
			})
		})
		return
	}

	a.asyncRunError(ctx, "TUN 模式", func() error {
		return a.KernelTuner.ToggleTun(ctx, enable)
	})
}

func (a *Application) handleSwitchMode(ctx context.Context, cmd domain.UICommand) {
	a.asyncRunError(ctx, "路由模式", func() error {
		return a.KernelTuner.SwitchMode(ctx, cmd.Payload)
	})
}

func (a *Application) handleToggleAllowLan(ctx context.Context, cmd domain.UICommand) {
	a.asyncRunError(ctx, "局域网代理", func() error {
		return a.KernelTuner.ToggleAllowLan(ctx, cmd.Payload == "true")
	})
}

func (a *Application) handleRequestEditPort(ctx context.Context, _ domain.UICommand) {
	go func() {
		if a.ui == nil {
			return
		}

		cMixed, cSocks, cHttp := a.KernelTuner.GetPortSnapshot()
		nMixed, nSocks, nHttp, ok := a.ui.ShowPortEditor(actionOriginFrom(ctx), cMixed, cSocks, cHttp)
		if !ok {
			return
		}

		a.asyncRunError(ctx, "端口设置", func() error {
			changed, err := a.KernelTuner.ApplyPortConfig(ctx, nMixed, nSocks, nHttp)
			if err != nil {
				return err
			}
			if changed && a.Cfg.GetConfig().General.SystemProxy {
				a.ProxyGuard.Sync()
			}
			return nil
		})
	}()
}
