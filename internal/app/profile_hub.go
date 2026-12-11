package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/core"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/fsutil"
	"mihomo-tray/internal/netutil"
	"mihomo-tray/internal/state"
)

const (
	maxConcurrentProfileUpdates  = 3
	activeProfilePrecheckTimeout = 3 * time.Minute
)

var (
	ErrProfileUpdating = errors.New("订阅正在更新，请稍后")
	errProfileTooLarge = fmt.Errorf("%w (%d MB)", fsutil.ErrSizeLimitExceeded, domain.MaxProfileBytes/(1024*1024))
)

type ProfileUpdateFailure struct {
	Path string
	Err  error
}

type BatchUpdateResult struct {
	Total         int
	Succeeded     int
	Skipped       int
	ActiveUpdated string
	Failures      []ProfileUpdateFailure
}

type ProfileHub struct {
	cfg           *config.Manager
	st            *state.RuntimeState
	onStateChange func()
	proxyPort     func() string
	locks         sync.Map
}

func NewProfileHub(cfg *config.Manager, st *state.RuntimeState, onStateChange func(), proxyPort func() string) *ProfileHub {
	return &ProfileHub{
		cfg:           cfg,
		st:            st,
		onStateChange: onStateChange,
		proxyPort:     proxyPort,
	}
}

func (h *ProfileHub) tryAcquireLock(path string) bool {
	_, loaded := h.locks.LoadOrStore(path, struct{}{})
	return !loaded
}

func (h *ProfileHub) releaseLock(path string) {
	h.locks.Delete(path)
}

func (h *ProfileHub) setSyncStatus(path string, status state.ProfileSyncStatus) {
	if h.st != nil {
		h.st.SetProfileSyncStatus(path, status)
	}
	if h.onStateChange != nil {
		h.onStateChange()
	}
}

func (h *ProfileHub) markUpdateFailed(targetRelPath string) {
	h.cfg.TryUpdate(func(cfg *domain.TrayConfig) bool {
		for i := range cfg.Profiles.Items {
			if cfg.Profiles.Items[i].Path == targetRelPath {
				r := cfg.Profiles.Items[i].Remote
				if r == nil || r.UpdateFailed {
					return false
				}
				r.UpdateFailed = true
				return true
			}
		}
		return false
	})
}

func (h *ProfileHub) DeferNextUpdate(targetRelPath string, nextUnix int64) {
	updated := h.cfg.TryUpdate(func(cfg *domain.TrayConfig) bool {
		for i := range cfg.Profiles.Items {
			if cfg.Profiles.Items[i].Path == targetRelPath {
				r := cfg.Profiles.Items[i].Remote
				if r == nil || !r.UpdateFailed {
					return false
				}
				r.NextUpdate = nextUnix
				return true
			}
		}
		return false
	})
	if updated && h.onStateChange != nil {
		h.onStateChange()
	}
}

func (h *ProfileHub) getActiveProxyPort() string {
	if h.proxyPort != nil {
		return h.proxyPort()
	}
	return ""
}

func logProfileFetchSuccess(msg, path string, usedDirectFallback bool) {
	if usedDirectFallback {
		slog.Info(msg, "path", path, "via", "direct")
		return
	}
	slog.Info(msg, "path", path)
}

func (h *ProfileHub) EnsureActiveValid(ctx context.Context) error {
	activePath := h.cfg.GetActivePath()
	if activePath == "" {
		return nil
	}

	valErr := h.cfg.ValidatePhysicalFile(activePath)
	if valErr == nil {
		return nil
	}

	if !h.tryAcquireLock(activePath) {
		return ErrProfileUpdating
	}
	defer h.releaseLock(activePath)

	p, ok := h.cfg.GetProfileByPath(activePath)
	if !ok || !p.IsRemote() {
		return valErr
	}

	fCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	usedDirect, err := h.fetchAndCommit(fCtx, activePath, p.Remote.URL, &p, true, false)
	if err != nil {
		return fmt.Errorf("远程拉取恢复失败: %w", err)
	}

	logProfileFetchSuccess("活跃配置已拉取恢复", activePath, usedDirect)
	return nil
}

func (h *ProfileHub) ImportLocal(displayName, sourcePath string) (targetRelPath string, err error) {
	cleanSrc := fsutil.ResolvePath(sourcePath, "")
	if cleanSrc == "" {
		return "", nil
	}

	if err := h.ValidateSource(cleanSrc); err != nil {
		return "", err
	}

	targetRelPath, _, err = h.cfg.SafeCopyUntrustedConfig(cleanSrc)
	if err != nil {
		return "", err
	}

	h.cfg.RegisterNewProfile(targetRelPath, displayName)
	slog.Info("导入本地配置成功", "path", targetRelPath)
	return targetRelPath, nil
}

func (h *ProfileHub) AddRemote(ctx context.Context, rawName, url string, autoUpdate bool, interval int) (targetRelPath string, err error) {
	trimmedURL := strings.TrimSpace(url)
	if trimmedURL == "" {
		return "", errProfileURLEmpty
	}
	cleanURL, ok := netutil.NormalizeHTTPURL(trimmedURL)
	if !ok {
		return "", errors.New("无效的订阅链接")
	}

	safeName, targetRelPath, err := h.cfg.AllocateRemoteProfilePath(rawName)
	if err != nil {
		return "", err
	}

	if !h.tryAcquireLock(targetRelPath) {
		return "", ErrProfileUpdating
	}
	defer h.releaseLock(targetRelPath)

	autoUpdate, interval = domain.NormalizeAutoUpdate(autoUpdate, interval)

	newItem := domain.ProfileItem{
		Name: safeName,
		Path: targetRelPath,
		Remote: &domain.RemoteMeta{
			URL:        cleanURL,
			AutoUpdate: autoUpdate,
			Interval:   interval,
		},
	}

	usedDirect, err := h.fetchAndCommit(ctx, targetRelPath, cleanURL, &newItem, false, false)
	if err != nil {
		return "", err
	}

	logProfileFetchSuccess("添加远程订阅成功", targetRelPath, usedDirect)
	return targetRelPath, nil
}

func (h *ProfileHub) UpdateRemote(ctx context.Context, targetRelPath string) error {
	if !h.tryAcquireLock(targetRelPath) {
		return ErrProfileUpdating
	}
	defer h.releaseLock(targetRelPath)

	p, ok := h.cfg.GetProfileByPath(targetRelPath)
	if !ok {
		h.setSyncStatus(targetRelPath, state.ProfileSyncIdle)
		return config.ErrProfileNotFound
	}
	if !p.IsRemote() {
		return errProfileURLEmpty
	}

	h.setSyncStatus(targetRelPath, state.ProfileSyncUpdating)
	defer h.setSyncStatus(targetRelPath, state.ProfileSyncIdle)

	usedDirect, err := h.fetchAndCommit(ctx, targetRelPath, p.Remote.URL, &p, true, true)
	if err != nil {
		if !errors.Is(err, context.Canceled) && ctx.Err() == nil &&
			!errors.Is(err, config.ErrProfileNotFound) &&
			(h.st == nil || !h.st.IsExiting()) {
			h.markUpdateFailed(targetRelPath)
		}
		return err
	}

	logProfileFetchSuccess("更新远程订阅成功", targetRelPath, usedDirect)
	return nil
}

func (h *ProfileHub) UpdateAllRemote(ctx context.Context) BatchUpdateResult {
	var targets []string
	for _, p := range h.cfg.GetProfiles() {
		if p.IsRemote() {
			targets = append(targets, p.Path)
		}
	}

	res := BatchUpdateResult{Total: len(targets)}
	if len(targets) == 0 {
		return res
	}

	sem := make(chan struct{}, maxConcurrentProfileUpdates)
	var wg sync.WaitGroup
	var mu sync.Mutex

dispatchLoop:
	for _, targetPath := range targets {
		select {
		case <-ctx.Done():
			break dispatchLoop
		case sem <- struct{}{}:
		}

		wg.Add(1)
		go func(relPath string) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					panicErr := fmt.Errorf("panic: %v", r)
					mu.Lock()
					res.Failures = append(res.Failures, ProfileUpdateFailure{Path: relPath, Err: panicErr})
					mu.Unlock()
				}
			}()

			err := h.UpdateRemote(ctx, relPath)
			if err == nil {
				mu.Lock()
				res.Succeeded++
				if h.cfg.GetActivePath() == relPath {
					res.ActiveUpdated = relPath
				}
				mu.Unlock()
				return
			}

			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				return
			}

			mu.Lock()
			if errors.Is(err, ErrProfileUpdating) || errors.Is(err, config.ErrProfileNotFound) {
				res.Skipped++
			} else {
				res.Failures = append(res.Failures, ProfileUpdateFailure{Path: relPath, Err: err})
			}
			mu.Unlock()
		}(targetPath)
	}

	wg.Wait()
	return res
}

func (h *ProfileHub) EditRemote(ctx context.Context, oldPath, newName, newURL string, newAutoUpdate bool, newInterval int) (urlChanged bool, err error) {
	trimmedURL := strings.TrimSpace(newURL)
	if trimmedURL == "" {
		return false, errProfileURLEmpty
	}
	cleanURL, ok := netutil.NormalizeHTTPURL(trimmedURL)
	if !ok {
		return false, errors.New("无效的订阅链接")
	}

	if !h.tryAcquireLock(oldPath) {
		return false, ErrProfileUpdating
	}
	defer h.releaseLock(oldPath)

	p, ok := h.cfg.GetProfileByPath(oldPath)
	if !ok {
		return false, config.ErrProfileNotFound
	}
	if !p.IsRemote() {
		return false, errProfileURLEmpty
	}

	newAutoUpdate, newInterval = domain.NormalizeAutoUpdate(newAutoUpdate, newInterval)

	if newName == p.Name && cleanURL == p.Remote.URL && newAutoUpdate == p.Remote.AutoUpdate && newInterval == p.Remote.Interval {
		return false, nil
	}

	urlChanged = (cleanURL != p.Remote.URL)
	scheduleChanged := (newAutoUpdate != p.Remote.AutoUpdate || newInterval != p.Remote.Interval)

	p.Name = newName
	p.Remote.URL = cleanURL
	p.Remote.AutoUpdate = newAutoUpdate
	p.Remote.Interval = newInterval

	if urlChanged {
		h.setSyncStatus(p.Path, state.ProfileSyncUpdating)
		defer h.setSyncStatus(p.Path, state.ProfileSyncIdle)

		usedDirect, err := h.fetchAndCommit(ctx, p.Path, cleanURL, &p, true, true)
		if err != nil {
			return false, err
		}
		logProfileFetchSuccess("更新订阅地址成功", p.Path, usedDirect)
		return true, nil
	}

	if scheduleChanged {
		p.Remote.NextUpdate = 0
	}
	h.cfg.UpsertProfile(p)
	return false, nil
}

func (h *ProfileHub) Delete(targetPath string) (wasActive bool, err error) {
	if targetPath == "" {
		return false, nil
	}
	if !h.tryAcquireLock(targetPath) {
		return false, ErrProfileUpdating
	}
	defer h.releaseLock(targetPath)

	wasActive = (targetPath == h.cfg.GetActivePath())
	err = h.cfg.DeleteProfile(targetPath)
	if err == nil {
		h.setSyncStatus(targetPath, state.ProfileSyncIdle)
	}
	return wasActive, err
}

func (h *ProfileHub) ValidateSource(sourcePath string) error {
	cleanSrc := fsutil.ResolvePath(sourcePath, "")
	if cleanSrc == "" {
		return config.ErrProfilePathEmpty
	}
	absPath, err := filepath.Abs(cleanSrc)
	if err != nil {
		return err
	}

	fi, err := os.Stat(absPath)
	if err != nil {
		return err
	}
	if fi.Size() > domain.MaxProfileBytes {
		return errProfileTooLarge
	}

	content, err := os.ReadFile(absPath)
	if err != nil {
		return err
	}

	return h.validateBytes(content)
}

func (h *ProfileHub) fetchAndCommit(ctx context.Context, targetRelPath, url string, item *domain.ProfileItem, requireExists, precheckActive bool) (bool, error) {
	if item.Remote == nil {
		return false, errProfileURLEmpty
	}

	res, err := h.cfg.FetchRemoteProfile(ctx, targetRelPath, url, h.getActiveProxyPort())
	if err != nil {
		return false, err
	}
	defer os.Remove(res.TempPath)

	tempBytes, err := os.ReadFile(res.TempPath)
	if err != nil {
		return false, err
	}

	if err := h.validateBytes(tempBytes); err != nil {
		return false, err
	}

	if precheckActive && targetRelPath == h.cfg.GetActivePath() {
		prep, err := core.ComposeRuntimeYAML(h.cfg.GetConfig(), tempBytes)
		if err != nil {
			return false, err
		}
		if err := core.TestConfig(ctx, core.GetKernelPath(h.cfg.BaseDir()), h.cfg.BaseDir(), prep.YAML, activeProfilePrecheckTimeout); err != nil {
			return false, err
		}
	}

	item.Remote.Upload = res.Upload
	item.Remote.Download = res.Download
	item.Remote.Total = res.Total
	item.Remote.Expire = res.Expire
	item.Remote.LastUpdate = time.Now().Unix()
	item.Remote.UpdateFailed = false
	item.Remote.NextUpdate = 0

	if err := h.cfg.CommitRemoteProfile(res.TempPath, targetRelPath, *item, requireExists); err != nil {
		return false, err
	}
	return res.UsedDirectFallback, nil
}

func (h *ProfileHub) validateBytes(content []byte) error {
	if len(content) == 0 {
		return config.ErrProfileEmpty
	}
	if len(content) > domain.MaxProfileBytes {
		return errProfileTooLarge
	}

	return core.ValidateProfileStatic(content)
}
