package app

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/core"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/state"
)

type KernelDeployer struct {
	cfg               *config.Manager
	st                *state.RuntimeState
	kernel            *core.KernelManager
	api               *core.APIClient
	lastRestartOrigin atomic.Uint32
}

func NewKernelDeployer(cfg *config.Manager, st *state.RuntimeState, kernel *core.KernelManager, api *core.APIClient) *KernelDeployer {
	return &KernelDeployer{
		cfg:    cfg,
		st:     st,
		kernel: kernel,
		api:    api,
	}
}

func (d *KernelDeployer) IsKernelRunning() bool {
	return d.st.GetPhase() == domain.PhaseRunning && !d.kernel.IsPaused()
}

func (d *KernelDeployer) LastRestartOrigin() domain.ActionOrigin {
	return domain.ActionOrigin(d.lastRestartOrigin.Load())
}

func (d *KernelDeployer) ClearRestartOrigin() {
	d.lastRestartOrigin.Store(uint32(domain.OriginSystem))
}

func (d *KernelDeployer) PrepareBootConfig() error {
	prep, err := d.prepareYAML(d.cfg.GetActivePath())
	if err != nil {
		return err
	}
	return d.commitRuntimeYAML(prep)
}

func (d *KernelDeployer) WriteMinimalConfig() error {
	prep, err := d.prepareYAML("")
	if err != nil {
		return err
	}
	return d.commitRuntimeYAML(prep)
}

func (d *KernelDeployer) PrecheckProfile(ctx context.Context, targetRelPath string, timeout time.Duration) error {
	prep, err := d.prepareYAML(targetRelPath)
	if err != nil {
		return err
	}
	if targetRelPath == "" {
		return nil
	}
	return core.TestConfig(ctx, core.GetKernelPath(d.cfg.BaseDir()), d.cfg.BaseDir(), prep.YAML, timeout)
}

func (d *KernelDeployer) ReloadConfig(ctx context.Context) error {
	activePath := d.cfg.GetActivePath()
	prep, err := d.prepareYAML(activePath)
	if err != nil {
		return err
	}

	if !d.IsKernelRunning() {
		if activePath != "" {
			if err := d.validatePrepared(ctx, prep); err != nil {
				return err
			}
		}
		if err := d.commitRuntimeYAML(prep); err != nil {
			return err
		}
		d.restartProcess(ctx)
		if activePath != "" {
			slog.Info("重载配置并启动内核", "path", activePath)
		} else {
			slog.Info("重载配置并启动内核")
		}
		return nil
	}

	if err := d.api.ForceReloadKernel(ctx, string(prep.YAML)); err != nil {
		return err
	}

	if err := d.commitRuntimeYAML(prep); err != nil {
		return err
	}

	if activePath != "" {
		slog.Info("重载配置成功", "path", activePath)
	} else {
		slog.Info("重载配置成功")
	}

	return nil
}

func (d *KernelDeployer) RestartKernel(ctx context.Context) error {
	slog.Info("正在重启内核")
	activePath := d.cfg.GetActivePath()
	prep, err := d.prepareYAML(activePath)
	if err != nil {
		return err
	}

	if activePath != "" {
		if err := d.validatePrepared(ctx, prep); err != nil {
			return err
		}
	}

	if err := d.commitRuntimeYAML(prep); err != nil {
		return err
	}
	d.restartProcess(ctx)
	return nil
}

func (d *KernelDeployer) DeployAndApply(ctx context.Context, targetRelPath, actionDesc string, onCommitted func()) error {
	prep, err := d.prepareYAML(targetRelPath)
	if err != nil {
		return err
	}

	if d.IsKernelRunning() {
		reloadErr := d.api.ForceReloadKernel(ctx, string(prep.YAML))
		if reloadErr == nil {
			if err := d.commitRuntimeYAML(prep); err != nil {
				return err
			}
			if onCommitted != nil {
				onCommitted()
			}
			logProfileApplied(actionDesc, targetRelPath)
			return nil
		}

		var apiErr *core.APIError
		if errors.As(reloadErr, &apiErr) ||
			errors.Is(reloadErr, context.Canceled) ||
			errors.Is(reloadErr, context.DeadlineExceeded) ||
			ctx.Err() != nil {
			return reloadErr
		}

		slog.Warn("热重载通信异常，校验后回退重启内核", "action", actionDesc, "path", targetRelPath, "err", reloadErr)
	}

	if targetRelPath != "" {
		if err := d.validatePrepared(ctx, prep); err != nil {
			return err
		}
	}

	if err := d.commitRuntimeYAML(prep); err != nil {
		return err
	}
	if onCommitted != nil {
		onCommitted()
	}
	d.restartProcess(ctx)
	logProfileApplied(actionDesc, targetRelPath)
	return nil
}

func logProfileApplied(actionDesc, path string) {
	if path != "" {
		slog.Info("配置应用成功", "action", actionDesc, "path", path)
		return
	}
	slog.Info("配置应用成功", "action", actionDesc)
}

func (d *KernelDeployer) restartProcess(ctx context.Context) {
	cfg := d.cfg.GetConfig()
	if cfg.Config.Tun.Enable {
		d.st.SetTunRequestedTime(time.Now())
	}
	d.lastRestartOrigin.Store(uint32(actionOriginFrom(ctx)))
	d.st.SetPhase(domain.PhaseInitializing)
	d.kernel.Restart()
}

func (d *KernelDeployer) prepareYAML(targetRelPath string) (*core.ComposeResult, error) {
	if targetRelPath != "" {
		if err := d.cfg.ValidatePhysicalFile(targetRelPath); err != nil {
			return nil, err
		}
	}
	return core.PrepareRuntimeYAML(d.cfg.GetConfig(), targetRelPath, d.cfg.BaseDir())
}

func (d *KernelDeployer) validatePrepared(ctx context.Context, prep *core.ComposeResult) error {
	return core.TestConfig(ctx, core.GetKernelPath(d.cfg.BaseDir()), d.cfg.BaseDir(), prep.YAML, core.DefaultValidationTimeout)
}

func (d *KernelDeployer) commitRuntimeYAML(prep *core.ComposeResult) error {
	if _, _, err := core.WriteRuntimeYAML(prep.YAML, d.cfg.BaseDir()); err != nil {
		return err
	}
	d.st.SetActualTunDevice(prep.TunDevice)
	return nil
}

// KEEP: DO NOT REMOVE. Reserved for future in-process kernel restart via REST API (POST /restart).
// Note: Bypasses supervisor daemon and Windows Job Object tracking.
// func (d *KernelDeployer) RestartKernelViaAPI(ctx context.Context) error {
// 	if !d.IsKernelRunning() {
// 		return domain.ErrKernelNotReady
// 	}
// 	if err := d.api.RestartKernel(ctx); err != nil {
// 		return err
// 	}
// 	if err := d.kernel.WaitForReady(ctx); err != nil {
// 		return err
// 	}
// 	slog.Debug("内核热重启成功")
// 	return nil
// }
