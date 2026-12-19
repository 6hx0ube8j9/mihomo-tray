package app

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
)

type Presenter struct {
	cfg      *config.Manager
	st       *state.RuntimeState
	notifyCh chan struct{}

	lastUIState domain.UIState
	mu          sync.RWMutex
}

func NewPresenter(cfg *config.Manager, st *state.RuntimeState, notifyCh chan struct{}) *Presenter {
	return &Presenter{
		cfg:         cfg,
		st:          st,
		notifyCh:    notifyCh,
		lastUIState: domain.UIState{IconState: domain.IconStop},
	}
}

func (p *Presenter) PushUIState() {
	if p.st.IsExiting() || p.st.IsActionBusy() {
		return
	}

	p.mu.Lock()
	newState := p.calculateUIStateLocked()
	changed := hasUIStateChanged(&newState, &p.lastUIState)
	if changed {
		p.lastUIState = newState
	}
	p.mu.Unlock()

	if changed {
		p.notify()
	}
}

func (p *Presenter) ForcePushUIState() {
	if p.st.IsExiting() {
		return
	}

	p.mu.Lock()
	p.lastUIState = p.calculateUIStateLocked()
	p.mu.Unlock()

	p.notify()
}

func (p *Presenter) GetSnapshot() domain.UIState {
	p.mu.RLock()
	defer p.mu.RUnlock()

	snapshot := p.lastUIState
	snapshot.ProfileItems = slices.Clone(p.lastUIState.ProfileItems)
	return snapshot
}

func (p *Presenter) notify() {
	select {
	case p.notifyCh <- struct{}{}:
	default:
	}
}

func (p *Presenter) calculateUIStateLocked() domain.UIState {
	cfg := p.cfg.GetConfig()
	isBusy, pendingPath := p.st.ActionVisualState()

	return domain.UIState{
		IconState:          p.resolveIconState(isBusy, cfg.Config.Tun.Enable, cfg.General.SystemProxy, p.lastUIState.IconState),
		IsBusy:             isBusy,
		IsUpdatingProfiles: p.st.IsProfileBatchUpdating(),
		IsTun:              cfg.Config.Tun.Enable,
		IsProxy:            cfg.General.SystemProxy,
		Mode:               cfg.Config.Mode,
		SystemTheme:        p.st.GetSystemTheme(),
		AutoStart:          cfg.General.Autostart,
		IsAdmin:            sys.IsAdmin(),
		RunAsAdmin:         cfg.General.RunAsAdmin,
		WebOpenMode:        cfg.General.WebOpenMode,
		RemoteWebUI:        cfg.General.RemoteWebUI,
		AllowLan:           cfg.Config.AllowLan,
		ProfileItems:       p.buildProfileItems(cfg.Profiles, pendingPath),
		MixedPort:          cfg.Config.MixedPort,
		SocksPort:          cfg.Config.SocksPort,
		HttpPort:           cfg.Config.Port,
	}
}

func (p *Presenter) buildProfileItems(profiles domain.ProfileManager, pendingPath string) []domain.UIProfileItem {
	displayActive := profiles.Active
	if pendingPath != "" {
		displayActive = pendingPath
	}

	syncStatuses := p.st.SnapshotProfileSyncStatuses()
	items := make([]domain.UIProfileItem, 0, len(profiles.Items))
	for _, prof := range profiles.Items {
		isRemote := prof.IsRemote()
		item := domain.UIProfileItem{
			Name:      truncateMiddle(prof.Name),
			Path:      prof.Path,
			IsActive:  prof.Path == displayActive && displayActive != "",
			IsPending: pendingPath != "" && prof.Path == pendingPath,
			IsRemote:  isRemote,
		}

		if isRemote {
			item.IsUpdating = syncStatuses[prof.Path] == state.ProfileSyncUpdating
			item.AutoUpdate = prof.IsAutoUpdateEnabled()
			item.Interval = prof.Remote.Interval
			item.LastUpdate = formatProfileLastUpdate(prof.Remote, item.IsUpdating)
		}
		items = append(items, item)
	}
	return items
}

func (p *Presenter) resolveIconState(isBusy, isTun, isProxy bool, lastIcon domain.IconState) domain.IconState {
	switch {
	case p.st.IsExiting():
		return domain.IconStop
	case isBusy:
		return lastIcon
	case p.st.GetPhase() != state.PhaseRunning:
		return domain.IconStop
	case !isTun:
		if isProxy {
			return domain.IconProxy
		}
		return domain.IconDefault
	case p.st.IsTunAlive() || p.st.IsTunStarting() || p.st.IsTunDropDebouncing():
		return domain.IconTun
	default:
		return domain.IconError
	}
}

func hasUIStateChanged(curr, last *domain.UIState) bool {
	if curr.IconState != last.IconState || curr.IsBusy != last.IsBusy ||
		curr.IsUpdatingProfiles != last.IsUpdatingProfiles ||
		curr.IsTun != last.IsTun || curr.IsProxy != last.IsProxy ||
		curr.Mode != last.Mode || curr.AllowLan != last.AllowLan ||
		curr.AutoStart != last.AutoStart || curr.RunAsAdmin != last.RunAsAdmin ||
		curr.WebOpenMode != last.WebOpenMode ||
		curr.RemoteWebUI != last.RemoteWebUI ||
		curr.IsAdmin != last.IsAdmin ||
		curr.SystemTheme != last.SystemTheme ||
		curr.MixedPort != last.MixedPort || curr.SocksPort != last.SocksPort ||
		curr.HttpPort != last.HttpPort {
		return true
	}

	return !slices.Equal(curr.ProfileItems, last.ProfileItems)
}

func truncateMiddle(name string) string {
	r := []rune(name)
	if len(r) <= 14 {
		return name
	}
	return string(r[:8]) + "..." + string(r[len(r)-6:])
}

func formatProfileLastUpdate(remote *domain.RemoteMeta, isUpdating bool) string {
	switch {
	case isUpdating:
		return "更新中..."
	case remote == nil:
		return ""
	case remote.UpdateFailed:
		return "更新失败"
	case remote.LastUpdate <= 0:
		return "从未更新"
	}

	diff := time.Since(time.Unix(remote.LastUpdate, 0))
	if diff < time.Minute {
		return "刚刚"
	}
	if days := int(diff / (24 * time.Hour)); days >= 1 {
		return fmt.Sprintf("%d 天前", days)
	}
	if hours := int(diff / time.Hour); hours >= 1 {
		return fmt.Sprintf("%d 小时前", hours)
	}
	return fmt.Sprintf("%d 分钟前", int(diff/time.Minute))
}