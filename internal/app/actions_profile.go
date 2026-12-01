package app

import (
	"context"
	"errors"
	"log/slog"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/state"
	"mihomo-tray/internal/sys"
)

func (a *Application) applyAndSyncRuntime(ctx context.Context, targetRelPath, actionDesc string) error {
	err := a.KernelDeployer.DeployAndApply(ctx, targetRelPath, actionDesc, func() {
		a.Cfg.SetActiveProfile(targetRelPath)
	})
	if err != nil {
		return err
	}

	a.ProxyGuard.Sync()
	a.ForceSyncAPI()
	a.WebUIService.ReloadIfActive()
	return nil
}

func (a *Application) applyActiveProfileUpdate(ctx context.Context, targetRelPath, actionDesc string) {
	a.runExclusiveProfileAction(ctx, state.ActionReload, "应用订阅更新", targetRelPath, func() error {
		if a.Cfg.GetActivePath() != targetRelPath {
			return nil
		}
		return a.applyAndSyncRuntime(ctx, targetRelPath, actionDesc)
	})
}

func (a *Application) handleProfileAdded(ctx context.Context, targetRelPath string) {
	if targetRelPath == "" {
		return
	}

	if a.Cfg.GetActivePath() == "" {
		a.runExclusiveProfileAction(ctx, state.ActionSwitchProfile, "激活配置", targetRelPath, func() error {
			if a.Cfg.GetActivePath() != "" {
				return nil
			}
			return a.applyAndSyncRuntime(ctx, targetRelPath, "激活配置")
		})
		return
	}
	a.Presenter.PushUIState()
}

func (a *Application) handleOpenProfileManager(_ context.Context, _ domain.UICommand) {
	if a.ui != nil {
		a.ui.ShowProfileManager(a.Presenter.GetSnapshot())
	}
}

func (a *Application) handleRequestAddLocal(ctx context.Context, _ domain.UICommand) {
	go func() {
		if a.ui == nil {
			return
		}
		path, ok := a.ui.OpenYAMLFileDialog(actionOriginFrom(ctx))
		if !ok {
			return
		}

		targetRelPath, err := a.ProfileHub.ImportLocal(path)
		if err != nil {
			a.notifyError(ctx, "导入配置", err)
			return
		}
		a.handleProfileAdded(ctx, targetRelPath)
	}()
}

func (a *Application) handleRequestAddRemote(ctx context.Context, _ domain.UICommand) {
	go func() {
		if a.ui == nil {
			return
		}
		next, ok := a.ui.ShowProfileInfoEditor(actionOriginFrom(ctx), "添加远程订阅", domain.ProfileInfo{
			IsRemote:   true,
			AutoUpdate: false,
			Interval:   domain.DefaultUpdateInterval,
		})
		if !ok {
			return
		}

		targetRelPath, err := a.ProfileHub.AddRemote(ctx, next.Name, next.URL, next.AutoUpdate, next.Interval)
		if err != nil {
			a.notifyError(ctx, "添加订阅", err)
			return
		}
		a.handleProfileAdded(ctx, targetRelPath)
	}()
}

func (a *Application) handleEditProfileInfo(ctx context.Context, cmd domain.UICommand) {
	p, ok := a.Cfg.GetProfileByPath(cmd.Payload)
	if !ok {
		return
	}

	go func(profile domain.ProfileItem) {
		if a.ui == nil {
			return
		}
		isRemote := profile.IsRemote()
		info := domain.ProfileInfo{
			Name:     profile.Name,
			IsRemote: isRemote,
			Interval: domain.DefaultUpdateInterval,
		}
		if isRemote {
			info.URL = profile.Remote.URL
			info.AutoUpdate = profile.Remote.AutoUpdate
			info.Interval = profile.Remote.Interval
		}

		next, ok := a.ui.ShowProfileInfoEditor(actionOriginFrom(ctx), "编辑配置", info)
		if !ok {
			return
		}

		if !isRemote {
			if profile.Name != next.Name {
				profile.Name = next.Name
				a.Cfg.UpsertProfile(profile)
				a.Presenter.ForcePushUIState()
			}
			return
		}

		a.asyncRunError(ctx, "编辑配置", func() error {
			urlChanged, err := a.ProfileHub.EditRemote(ctx, profile.Path, next.Name, next.URL, next.AutoUpdate, next.Interval)
			if err != nil {
				return err
			}
			if urlChanged && a.Cfg.GetActivePath() == profile.Path {
				a.applyActiveProfileUpdate(ctx, profile.Path, "应用订阅地址变更")
			}
			return nil
		}, "path", profile.Path)
	}(p)
}

func (a *Application) handleUpdateRemoteProfile(ctx context.Context, cmd domain.UICommand) {
	p, ok := a.Cfg.GetProfileByPath(cmd.Payload)
	if !ok || !p.IsRemote() {
		return
	}

	go func(targetPath string) {
		defer func() {
			if r := recover(); r != nil {
				a.reportPanic(ctx, "更新订阅", r)
			}
		}()

		err := a.ProfileHub.UpdateRemote(ctx, targetPath)
		if err != nil {
			if !a.State.IsExiting() && ctx.Err() == nil &&
				!errors.Is(err, context.Canceled) &&
				!errors.Is(err, ErrProfileUpdating) &&
				!errors.Is(err, config.ErrProfileNotFound) {
				slog.Error("更新订阅失败", "path", targetPath, "err", err)
			}
			return
		}

		if !a.State.IsExiting() && ctx.Err() == nil && a.Cfg.GetActivePath() == targetPath {
			a.applyActiveProfileUpdate(ctx, targetPath, "应用订阅更新")
		}
	}(p.Path)
}

func (a *Application) handleUpdateAllRemoteProfiles(ctx context.Context, _ domain.UICommand) {
	if !a.State.TryBeginProfileBatchUpdate() {
		return
	}

	a.Presenter.ForcePushUIState()

	go func() {
		ended := false
		endBatch := func() {
			if !ended {
				ended = true
				a.State.EndProfileBatchUpdate()
				a.Presenter.ForcePushUIState()
			}
		}

		defer func() {
			endBatch()
			if r := recover(); r != nil {
				a.reportPanic(ctx, "更新全部", r)
			}
		}()

		res := a.ProfileHub.UpdateAllRemote(ctx)
		endBatch()

		if a.State.IsExiting() || ctx.Err() != nil || res.Total == 0 {
			return
		}

		for _, f := range res.Failures {
			slog.Error("批量更新订阅失败", "path", f.Path, "err", f.Err)
		}

		if res.ActiveUpdated != "" && a.Cfg.GetActivePath() == res.ActiveUpdated {
			a.applyActiveProfileUpdate(ctx, res.ActiveUpdated, "应用订阅更新")
		}
	}()
}

func (a *Application) handleSwitchProfile(ctx context.Context, cmd domain.UICommand) {
	target := cmd.Payload
	if target == "" {
		a.Presenter.ForcePushUIState()
		a.notifyError(ctx, "切换配置", config.ErrProfilePathEmpty)
		return
	}
	if a.Cfg.GetActivePath() == target {
		a.handleReloadConfig(ctx, cmd)
		return
	}

	a.runExclusiveProfileAction(ctx, state.ActionSwitchProfile, "切换配置", target, func() error {
		if a.Cfg.GetActivePath() == target {
			return nil
		}
		if err := a.Cfg.ValidatePhysicalFile(target); err != nil {
			return err
		}
		return a.applyAndSyncRuntime(ctx, target, "切换配置")
	})
}

func (a *Application) handleRemoveProfile(ctx context.Context, cmd domain.UICommand) {
	targetPath := cmd.Payload
	if targetPath == "" {
		return
	}

	go func(path string) {
		if a.ui == nil || !a.ui.ShowConfirm(actionOriginFrom(ctx), "删除配置", "确定删除该配置及本地文件？") {
			return
		}

		a.runExclusiveAction(ctx, state.ActionSwitchProfile, "删除配置", func() error {
			wasActive, err := a.ProfileHub.Delete(path)
			if err != nil {
				return err
			}

			if wasActive {
				a.FallbackToEmpty(ctx, "当前配置已被删除")
			}
			return nil
		})
	}(targetPath)
}

func (a *Application) handleMoveProfileUp(_ context.Context, cmd domain.UICommand) {
	if a.Cfg.MoveProfile(cmd.Payload, -1) {
		a.Presenter.ForcePushUIState()
	}
}

func (a *Application) handleMoveProfileDown(_ context.Context, cmd domain.UICommand) {
	if a.Cfg.MoveProfile(cmd.Payload, 1) {
		a.Presenter.ForcePushUIState()
	}
}

func (a *Application) openProfile(targetRelPath string) error {
	if err := a.Cfg.ValidatePhysicalFile(targetRelPath); err != nil {
		return err
	}
	return sys.ExecuteSystemCommand(a.Cfg.GetProfileAbsPath(targetRelPath))
}

func (a *Application) handleOpenConfigFile(ctx context.Context, cmd domain.UICommand) {
	if cmd.Payload == "" {
		a.showError(ctx, "打开配置", config.ErrProfilePathEmpty.Error())
		return
	}
	a.asyncRunError(ctx, "打开配置", func() error {
		return a.openProfile(cmd.Payload)
	})
}

func (a *Application) handleEditCurrentConfig(ctx context.Context, _ domain.UICommand) {
	active := a.Cfg.GetActivePath()
	if active == "" {
		a.showError(ctx, "编辑配置", config.ErrProfilePathEmpty.Error())
		return
	}
	a.asyncRunError(ctx, "编辑配置", func() error {
		return a.openProfile(active)
	})
}
