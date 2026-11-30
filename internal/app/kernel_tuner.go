package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/core"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/netutil"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
)

const apiSyncTimeout = 3 * time.Second

type KernelTuner struct {
	cfg       *config.Manager
	st        *state.RuntimeState
	api       *core.APIClient
	forceSync func()
}

func NewKernelTuner(cfg *config.Manager, st *state.RuntimeState, api *core.APIClient, forceSync func()) *KernelTuner {
	return &KernelTuner{
		cfg:       cfg,
		st:        st,
		api:       api,
		forceSync: forceSync,
	}
}

func (t *KernelTuner) triggerForceSync() {
	if t.forceSync != nil {
		t.forceSync()
	}
}

func (t *KernelTuner) execAPI(ctx context.Context, call func(context.Context) error, allowSoftTimeout bool) error {
	reqCtx, cancel := context.WithTimeout(ctx, apiSyncTimeout)
	defer cancel()

	err := call(reqCtx)
	if err == nil {
		return nil
	}
	if allowSoftTimeout && ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		return nil
	}
	return err
}

func (t *KernelTuner) syncAPI(ctx context.Context, allowSoftTimeout bool, call func(context.Context) error, commit func()) error {
	if t.st.GetPhase() != domain.PhaseRunning {
		return errKernelNotReady
	}

	if !t.st.TryBeginAction(state.ActionSyncAPI) {
		return errSystemBusy
	}
	defer func() {
		t.st.EndAction()
		t.triggerForceSync()
	}()

	if err := t.execAPI(ctx, call, allowSoftTimeout); err != nil {
		return err
	}
	if commit != nil {
		commit()
	}
	return nil
}

func (t *KernelTuner) ValidateEnableTun() error {
	if t.st.GetPhase() != domain.PhaseRunning {
		return errKernelNotReady
	}
	targetDev := t.st.GetEffectiveTunDevice()
	if sys.IsTunActive(targetDev) {
		return errTunDeviceBusy
	}
	return nil
}

func (t *KernelTuner) ToggleTun(ctx context.Context, enable bool) error {
	if t.cfg.GetConfig().Config.Tun.Enable == enable {
		return nil
	}

	if enable {
		if err := t.ValidateEnableTun(); err != nil {
			return err
		}
	} else if t.st.GetPhase() != domain.PhaseRunning {
		return errKernelNotReady
	}

	return t.syncAPI(ctx, true, func(reqCtx context.Context) error {
		return t.api.UpdateTun(reqCtx, enable, t.st.GetActualTunDevice())
	}, func() {
		t.cfg.Update(func(c *domain.TrayConfig) { c.Config.Tun.Enable = enable })
		t.st.ClearTunLost()
		if enable {
			t.st.SetTunRequestedTime(time.Now())
		} else {
			t.st.ClearTunStarting()
		}
	})
}

func (t *KernelTuner) SwitchMode(ctx context.Context, mode string) error {
	if mode == t.cfg.GetConfig().Config.Mode {
		return nil
	}

	return t.syncAPI(ctx, false, func(reqCtx context.Context) error {
		return t.api.UpdateMode(reqCtx, mode)
	}, func() {
		t.cfg.Update(func(c *domain.TrayConfig) { c.Config.Mode = mode })
	})
}

func (t *KernelTuner) ToggleAllowLan(ctx context.Context, enable bool) error {
	if enable == t.cfg.GetConfig().Config.AllowLan {
		return nil
	}

	return t.syncAPI(ctx, false, func(reqCtx context.Context) error {
		return t.api.UpdateAllowLan(reqCtx, enable)
	}, func() {
		t.cfg.Update(func(c *domain.TrayConfig) {
			c.Config.AllowLan = enable
		})
	})
}

func (t *KernelTuner) GetPortSnapshot() (mixed, socks, httpPort int) {
	cfg := t.cfg.GetConfig()
	return cfg.Config.MixedPort, cfg.Config.SocksPort, cfg.Config.Port
}

func (t *KernelTuner) ApplyPortConfig(ctx context.Context, mixed, socks, httpPort int) (bool, error) {
	if !netutil.IsValidPort(mixed) || !netutil.IsValidPort(socks) || !netutil.IsValidPort(httpPort) {
		return false, errInvalidPort
	}

	if !t.st.TryBeginAction(state.ActionSyncAPI) {
		return false, errSystemBusy
	}
	defer func() {
		t.st.EndAction()
		t.triggerForceSync()
	}()

	cMixed, cSocks, cHttp := t.GetPortSnapshot()
	if mixed == cMixed && socks == cSocks && httpPort == cHttp {
		return false, nil
	}

	commit := func() {
		t.cfg.Update(func(c *domain.TrayConfig) {
			c.Config.MixedPort = mixed
			c.Config.SocksPort = socks
			c.Config.Port = httpPort
		})
	}

	if t.st.GetPhase() != domain.PhaseRunning {
		commit()
		return true, nil
	}

	if err := t.execAPI(ctx, func(reqCtx context.Context) error {
		return t.api.UpdatePorts(reqCtx, mixed, socks, httpPort)
	}, false); err != nil {
		return false, err
	}

	commit()
	return true, nil
}

func (t *KernelTuner) ReconcilePrivilege() {
	if sys.IsAdmin() {
		return
	}
	if t.cfg.GetConfig().Config.Tun.Enable {
		slog.Warn("当前无管理员权限，自动停用 TUN 模式")
		t.cfg.Update(func(c *domain.TrayConfig) {
			c.Config.Tun.Enable = false
		})
	}
}
