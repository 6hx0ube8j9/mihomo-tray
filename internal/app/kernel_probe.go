package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/core"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
)

const kernelAPIPollTimeout = 1500 * time.Millisecond

type KernelProbe struct {
	cfg           *config.Manager
	st            *state.RuntimeState
	api           *core.APIClient
	tunDropWarned bool
}

func NewKernelProbe(cfg *config.Manager, st *state.RuntimeState, api *core.APIClient) *KernelProbe {
	return &KernelProbe{
		cfg: cfg,
		st:  st,
		api: api,
	}
}

type KernelDiff struct {
	Mode         *string
	LogLevel     *string
	UnifiedDelay *bool
	AllowLan     *bool
	MixedPort    *int
	Port         *int
	SocksPort    *int
	TunEnable    *bool
}

func (d *KernelDiff) HasChanges() bool {
	return d.Mode != nil || d.LogLevel != nil || d.UnifiedDelay != nil ||
		d.AllowLan != nil || d.MixedPort != nil || d.Port != nil ||
		d.SocksPort != nil || d.TunEnable != nil
}

func (d *KernelDiff) Apply(c *domain.TrayConfig) {
	if d.Mode != nil {
		c.Config.Mode = *d.Mode
	}
	if d.LogLevel != nil {
		c.Config.LogLevel = *d.LogLevel
	}
	if d.UnifiedDelay != nil {
		c.Config.UnifiedDelay = *d.UnifiedDelay
	}
	if d.AllowLan != nil {
		c.Config.AllowLan = *d.AllowLan
	}
	if d.MixedPort != nil {
		c.Config.MixedPort = *d.MixedPort
	}
	if d.Port != nil {
		c.Config.Port = *d.Port
	}
	if d.SocksPort != nil {
		c.Config.SocksPort = *d.SocksPort
	}
	if d.TunEnable != nil {
		c.Config.Tun.Enable = *d.TunEnable
	}
}

type ProbeResult struct {
	Changed        bool
	PortChanged    bool
	TunRollback    bool
	RollbackReason string
	ActionGen      uint64
	Diff           KernelDiff
}

func (p *KernelProbe) pollGuard() (uint64, bool) {
	if p.st.IsExiting() || p.st.GetPhase() != state.PhaseRunning {
		return 0, false
	}
	action, gen := p.st.ActionSnapshot()
	if action != state.ActionNone {
		return 0, false
	}
	return gen, true
}

func (p *KernelProbe) PollStatus(ctx context.Context) ProbeResult {
	genBefore, ok := p.pollGuard()
	if !ok {
		return ProbeResult{}
	}

	qCtx, cancel := context.WithTimeout(ctx, kernelAPIPollTimeout)
	defer cancel()

	resp, err := p.api.GetKernelStatus(qCtx)
	if err != nil || resp == nil {
		return ProbeResult{}
	}
	if genAfter, ok := p.pollGuard(); !ok || genAfter != genBefore {
		return ProbeResult{}
	}

	res := ProbeResult{ActionGen: genBefore}

	targetDev := resp.Tun.Device
	if targetDev == "" {
		targetDev = p.st.GetEffectiveTunDevice()
	} else if targetDev != p.st.GetActualTunDevice() {
		p.st.SetActualTunDevice(targetDev)
		res.Changed = true
	}

	cfg := p.cfg.GetConfig()
	wantTun := cfg.Config.Tun.Enable

	realAlive := false
	if wantTun || resp.Tun.Enable || p.st.IsTunAlive() {
		realAlive = sys.IsTunActive(targetDev)
	}
	if p.st.IsTunAlive() != realAlive {
		p.st.SetTunAlive(realAlive)
		if !realAlive && wantTun {
			p.st.SetTunLostTime(time.Now())
		} else {
			p.st.ClearTunLost()
		}
		res.Changed = true
	}

	p.reconcileTunStatus(&res, resp, wantTun, targetDev, realAlive)

	if resp.Mode != "" && resp.Mode != cfg.Config.Mode {
		slog.Debug("内核路由模式更新", "from", cfg.Config.Mode, "to", resp.Mode)
		m := resp.Mode
		res.Diff.Mode = &m
	}

	if resp.LogLevel != "" && resp.LogLevel != cfg.Config.LogLevel {
		l := resp.LogLevel
		res.Diff.LogLevel = &l
	}

	if resp.UnifiedDelay != nil && *resp.UnifiedDelay != cfg.Config.UnifiedDelay {
		res.Diff.UnifiedDelay = resp.UnifiedDelay
	}

	if resp.AllowLan != nil && *resp.AllowLan != cfg.Config.AllowLan {
		slog.Debug("内核局域网代理更新", "from", cfg.Config.AllowLan, "to", *resp.AllowLan)
		res.Diff.AllowLan = resp.AllowLan
	}

	if resp.MixedPort != nil && *resp.MixedPort != cfg.Config.MixedPort {
		res.Diff.MixedPort = resp.MixedPort
		res.PortChanged = true
	}

	if resp.Port != nil && *resp.Port != cfg.Config.Port {
		res.Diff.Port = resp.Port
		res.PortChanged = true
	}

	if resp.SocksPort != nil && *resp.SocksPort != cfg.Config.SocksPort {
		res.Diff.SocksPort = resp.SocksPort
	}

	if res.Diff.HasChanges() {
		res.Changed = true
	}

	return res
}

func (p *KernelProbe) reconcileTunStatus(
	res *ProbeResult,
	resp *core.KernelStatus,
	wantTun bool,
	targetDev string,
	realAlive bool,
) {
	if !sys.IsAdmin() {
		return
	}

	if !wantTun {
		p.tunDropWarned = false
		if resp.Tun.Enable && realAlive {
			slog.Info("外部已开启 TUN，同步状态", "device", targetDev)
			p.st.ClearTunStarting()
			p.st.ClearTunLost()
			v := true
			res.Diff.TunEnable = &v
		}
		return
	}

	if resp.Tun.Enable && realAlive {
		p.tunDropWarned = false
		if p.st.IsTunStarting() {
			p.st.ClearTunStarting()
			slog.Info("TUN 模式已就绪", "device", targetDev)
			res.Changed = true
		}
		return
	}

	if p.st.IsTunStartingTimedOut() {
		p.tunDropWarned = false
		res.TunRollback = true
		res.RollbackReason = "启动超时 (20s)"
		res.Changed = true
		return
	}

	if p.st.IsTunStarting() {
		p.tunDropWarned = false
		if !resp.Tun.Enable && resp.Tun.Device != "" && realAlive {
			res.TunRollback = true
			res.RollbackReason = fmt.Sprintf("虚拟网卡 %s 已被其他程序占用", targetDev)
			res.Changed = true
		}
		return
	}

	if !resp.Tun.Enable && !realAlive {
		p.tunDropWarned = false
		slog.Info("外部已关闭 TUN，同步状态", "device", targetDev)
		p.st.ClearTunLost()
		v := false
		res.Diff.TunEnable = &v
		return
	}

	if resp.Tun.Enable && !realAlive && !p.st.IsTunDropDebouncing() && !p.tunDropWarned {
		p.tunDropWarned = true
		slog.Warn("TUN 虚拟网卡掉线", "device", targetDev)
		res.Changed = true
	}
}
