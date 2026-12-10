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
	a.asyncRunError(ctx, "系统代理", func() error {
		return a.ProxyGuard.SetProxy(cmd.Payload == "true")
	})
}

func (a *Application) runKernelTune(ctx context.Context, title string, task func() (bool, error)) {
	a.asyncRunError(ctx, title, func() error {
		changed, err := task()
		if err != nil {
			return err
		}
		if changed {
			a.WebUIService.ReloadIfActive()
		}
		return nil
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

	a.runKernelTune(ctx, "TUN 模式", func() (bool, error) {
		return a.KernelTuner.ToggleTun(ctx, enable)
	})
}

func (a *Application) handleSwitchMode(ctx context.Context, cmd domain.UICommand) {
	a.runKernelTune(ctx, "路由模式", func() (bool, error) {
		return a.KernelTuner.SwitchMode(ctx, cmd.Payload)
	})
}

func (a *Application) handleToggleAllowLan(ctx context.Context, cmd domain.UICommand) {
	a.runKernelTune(ctx, "局域网代理", func() (bool, error) {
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

		a.runKernelTune(ctx, "端口设置", func() (bool, error) {
			changed, err := a.KernelTuner.ApplyPortConfig(ctx, nMixed, nSocks, nHttp)
			if err == nil && changed && a.Cfg.GetConfig().General.SystemProxy {
				a.ProxyGuard.Sync()
			}
			return changed, err
		})
	}()
}
