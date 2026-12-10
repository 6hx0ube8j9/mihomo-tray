package webui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mihomo-tray/internal/browser"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/fsutil"
	"mihomo-tray/internal/sys"
)

var (
	ErrCacheBusy           = errors.New("缓存文件被占用，请稍后重试")
	ErrPanelBusy           = errors.New("面板运行中，请先关闭")
	ErrWebView2Unavailable = errors.New("未安装 WebView2 运行时")
	ErrInvalidBrowserPath  = errors.New("自定义浏览器路径无效")
	ErrBrowserNotFound     = errors.New("未找到支持 App 模式的浏览器")

	errLaunchAborted = errors.New("面板启动已中止")
)

type Config struct {
	APIAddr              string
	Secret               string
	ProxyPort            string
	BaseDir              string
	UIName               string
	WebOpenMode          string
	RemoteWebUI          bool
	RemoteWebUIURL       string
	CustomBrowserEnabled bool
	CustomBrowserPath    string
	IsDark               bool
}

type webviewSession interface {
	Destroy()
	SetDarkMode(isDark bool)
	Reload() error
	Navigate(targetURL string) error
}

type Manager struct {
	debugPort       string
	isolatedExeName string
	activeSignature string
	activeCarrier   string
	syncedLaunchKey string
	setupGen        uint64
	isolatedPID     atomic.Uint32
	hwnd            atomic.Uintptr
	launchMu        sync.Mutex
	stateMu         sync.Mutex
	abortCh         chan struct{}

	wvMu sync.RWMutex
	wv   webviewSession

	cacheDirMu       sync.Mutex
	resolvedCacheDir string
}

func NewManager() *Manager {
	return &Manager{
		abortCh: make(chan struct{}),
	}
}

func (m *Manager) Launch(cfg Config, onReady func()) error {
	if onReady != nil {
		defer onReady()
	}

	if !m.launchMu.TryLock() {
		return nil
	}
	defer m.launchMu.Unlock()

	return m.launchLocked(cfg, m.currentAbortCh())
}

func (m *Manager) Sync(cfg Config) error {
	if !m.launchMu.TryLock() {
		return nil
	}
	defer m.launchMu.Unlock()

	if !m.IsActive() {
		return nil
	}
	if m.tryNavigateInPlace(cfg) {
		return nil
	}

	m.cleanupSessions()
	return m.launchLocked(cfg, m.currentAbortCh())
}

func (m *Manager) InvalidateSetup() {
	m.stateMu.Lock()
	m.setupGen++
	m.syncedLaunchKey = ""
	m.stateMu.Unlock()
}

func (m *Manager) Reload() error {
	m.wvMu.RLock()
	wv := m.wv
	m.wvMu.RUnlock()
	if wv != nil {
		return wv.Reload()
	}
	return m.reloadChromium()
}

func (m *Manager) IsActive() bool {
	m.wvMu.RLock()
	isNativeActive := m.wv != nil
	m.wvMu.RUnlock()

	isChromiumActive := m.isChromiumActive(isNativeActive)
	return isNativeActive || isChromiumActive
}

func (m *Manager) UpdateTheme(isDark bool) {
	m.wvMu.RLock()
	defer m.wvMu.RUnlock()

	if m.wv != nil {
		m.wv.SetDarkMode(isDark)
	}
}

func (m *Manager) Cleanup() {
	m.stateMu.Lock()
	if m.abortCh != nil {
		close(m.abortCh)
	}
	m.abortCh = make(chan struct{})
	m.stateMu.Unlock()

	m.cleanupSessions()
}

func (m *Manager) ClearCache(baseDir string) error {
	if !m.launchMu.TryLock() {
		return ErrPanelBusy
	}
	defer m.launchMu.Unlock()

	if m.IsActive() {
		return ErrPanelBusy
	}

	m.InvalidateSetup()
	resetWebViewRecoveryState()

	m.cacheDirMu.Lock()
	m.resolvedCacheDir = ""
	m.cacheDirMu.Unlock()

	var targets []string
	if baseDir != "" {
		targets = append(targets, filepath.Clean(filepath.Join(baseDir, domain.WebCacheDir)))
	}

	var fallbackParent string
	if userCache, err := os.UserCacheDir(); err == nil && userCache != "" {
		fallbackParent = filepath.Clean(filepath.Join(userCache, domain.FallbackCacheAppDir))
		fallbackCache := filepath.Join(fallbackParent, domain.WebCacheDir)
		if len(targets) == 0 || !strings.EqualFold(targets[0], fallbackCache) {
			targets = append(targets, fallbackCache)
		}
	}

	var lastErr error
	for _, cacheDir := range targets {
		var dirErr error
		for i := 0; i < 2; i++ {
			if err := os.RemoveAll(cacheDir); err == nil {
				dirErr = nil
				break
			} else {
				dirErr = err
				if i == 0 {
					time.Sleep(120 * time.Millisecond)
				}
			}
		}
		if dirErr != nil {
			lastErr = dirErr
		}
	}

	if fallbackParent != "" {
		_ = os.Remove(fallbackParent)
	}

	if lastErr != nil {
		return fmt.Errorf("%w: %w", ErrCacheBusy, lastErr)
	}
	return nil
}

func (m *Manager) launchLocked(cfg Config, abortCh <-chan struct{}) error {
	mode := domain.NormalizeWebOpenMode(cfg.WebOpenMode)
	customPath := strings.TrimSpace(cfg.CustomBrowserPath)

	switch mode {
	case domain.WebOpenModeBrowser:
		return m.launchBrowserMode(cfg, cfg.CustomBrowserEnabled, customPath, abortCh)
	case domain.WebOpenModeWebView:
		return m.launchWebViewMode(cfg, abortCh)
	case domain.WebOpenModeApp:
		return m.launchAppMode(cfg, cfg.CustomBrowserEnabled, customPath, abortCh)
	default:
		return m.launchAutoMode(cfg, abortCh)
	}
}

func (m *Manager) tryNavigateInPlace(cfg Config) bool {
	mode := domain.NormalizeWebOpenMode(cfg.WebOpenMode)
	if mode == domain.WebOpenModeBrowser {
		return false
	}

	m.wvMu.RLock()
	wv := m.wv
	m.wvMu.RUnlock()

	if wv != nil {
		if mode != domain.WebOpenModeWebView && mode != domain.WebOpenModeAuto {
			return false
		}
		const carrier = domain.WebOpenModeWebView

		finalURL, _, launchKey, setupGen := m.prepareLaunchURL(cfg, carrier)
		if err := wv.Navigate(finalURL); err != nil {
			slog.Warn("WebView2 原地跳转失败，回退重开", "err", err)
			return false
		}
		m.commitActiveSession(mode, carrier, launchKey, setupGen)
		return true
	}

	if !m.isChromiumActive(false) {
		return false
	}

	var sig, carrier string
	switch mode {
	case domain.WebOpenModeApp:
		browserPath, dirName, err := resolveAppBrowser(cfg.BaseDir, cfg.CustomBrowserEnabled, strings.TrimSpace(cfg.CustomBrowserPath))
		if err != nil {
			return false
		}
		appSig := buildAppSignature(browserPath, dirName)
		if m.getActiveCarrier() != appSig {
			return false
		}
		sig, carrier = appSig, appSig
	case domain.WebOpenModeAuto:
		if m.getActiveSignature() != domain.WebOpenModeAuto {
			return false
		}
		carrier = m.getActiveCarrier()
		if carrier == "" {
			return false
		}
		sig = domain.WebOpenModeAuto
	default:
		return false
	}

	finalURL, _, launchKey, setupGen := m.prepareLaunchURL(cfg, carrier)
	if err := m.navigateChromium(finalURL); err != nil {
		slog.Warn("Chromium 原地跳转失败，回退重开", "err", err)
		return false
	}
	m.commitActiveSession(sig, carrier, launchKey, setupGen)
	return true
}

func (m *Manager) launchBrowserMode(cfg Config, customEnabled bool, customPath string, abortCh <-chan struct{}) error {
	if m.IsActive() {
		m.cleanupSessions()
	}
	if isAborted(abortCh) {
		return nil
	}

	if !customEnabled {
		return m.launchSystemBrowser(cfg)
	}

	resolvedPath := fsutil.ResolvePath(customPath, cfg.BaseDir)
	if !browser.IsExecutable(resolvedPath, "") {
		return fmt.Errorf("%w: %s", ErrInvalidBrowserPath, customPath)
	}

	carrier := domain.WebOpenModeBrowser + "|" + strings.ToLower(filepath.Clean(resolvedPath))
	finalURL, _, launchKey, setupGen := m.prepareLaunchURL(cfg, carrier)
	if err := m.openCustomBrowserTab(resolvedPath, finalURL); err != nil {
		return err
	}
	m.commitLaunchSync(launchKey, setupGen)
	return nil
}

func (m *Manager) launchWebViewMode(cfg Config, abortCh <-chan struct{}) error {
	cacheRoot, err := m.resolveCacheRoot(cfg.BaseDir)
	if err != nil {
		return fmt.Errorf("WebView2 缓存目录不可写: %w", err)
	}

	const sig = domain.WebOpenModeWebView
	if m.tryReuseWindow(sig) {
		return nil
	}

	return m.startWebViewWindow(cfg, cacheRoot, sig, sig, abortCh)
}

func (m *Manager) launchAppMode(cfg Config, customEnabled bool, customPath string, abortCh <-chan struct{}) error {
	cacheRoot, err := m.resolveCacheRoot(cfg.BaseDir)
	if err != nil {
		return fmt.Errorf("App 模式缓存目录不可写: %w", err)
	}

	browserPath, dirName, err := resolveAppBrowser(cfg.BaseDir, customEnabled, customPath)
	if err != nil {
		return err
	}

	sig := buildAppSignature(browserPath, dirName)
	if m.tryReuseWindow(sig) {
		return nil
	}

	return m.startChromiumWindow(cfg, cacheRoot, browserPath, dirName, sig, sig, abortCh)
}

func (m *Manager) launchAutoMode(cfg Config, abortCh <-chan struct{}) error {
	cacheRoot, err := m.resolveCacheRoot(cfg.BaseDir)
	if err != nil {
		if isAborted(abortCh) {
			return nil
		}
		slog.Warn("缓存目录不可写，改用系统浏览器", "err", err)
		return m.launchSystemBrowser(cfg)
	}

	const sig = domain.WebOpenModeAuto
	if m.tryReuseWindow(sig) {
		return nil
	}

	err = m.startWebViewWindow(cfg, cacheRoot, sig, domain.WebOpenModeWebView, abortCh)
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if !errors.Is(err, ErrWebView2Unavailable) {
		slog.Warn("WebView2 启动失败，尝试降级", "err", err)
	}

	if isAborted(abortCh) {
		return nil
	}

	if browserPath, dirName := browser.DetectChromium(); browserPath != "" {
		appCarrier := buildAppSignature(browserPath, dirName)
		err = m.startChromiumWindow(cfg, cacheRoot, browserPath, dirName, sig, appCarrier, abortCh)
		if err == nil {
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		slog.Warn("App 模式启动失败，改用系统浏览器", "path", browserPath, "err", err)
	}

	if isAborted(abortCh) {
		return nil
	}

	return m.launchSystemBrowser(cfg)
}

func (m *Manager) launchSystemBrowser(cfg Config) error {
	finalURL, _, launchKey, setupGen := m.prepareLaunchURL(cfg, domain.WebOpenModeBrowser+"|system")
 	if err := m.openSystemBrowser(finalURL); err != nil {
 		return err
 	}
 	m.commitLaunchSync(launchKey, setupGen)
 	return nil
 }

func (m *Manager) startWebViewWindow(cfg Config, cacheRoot, sig, carrier string, abortCh <-chan struct{}) error {
	return m.startWindow(cfg, sig, carrier, abortCh, func(finalURL, _ string) error {
		return m.launchWebView2(cfg, cacheRoot, finalURL, abortCh)
	}, m.cleanupWebView2)
}

func (m *Manager) startChromiumWindow(cfg Config, cacheRoot, browserPath, dirName, sig, carrier string, abortCh <-chan struct{}) error {
	return m.startWindow(cfg, sig, carrier, abortCh, func(finalURL, appHostPort string) error {
		return m.launchChromiumApp(cfg, cacheRoot, browserPath, dirName, finalURL, appHostPort, abortCh)
	}, m.cleanupChromium)
}

func (m *Manager) startWindow(
	cfg Config,
	sig, carrier string,
	abortCh <-chan struct{},
	launch func(finalURL, appHostPort string) error,
	cleanup func(),
) error {
	if isAborted(abortCh) {
		return nil
	}

	finalURL, appHostPort, launchKey, setupGen := m.prepareLaunchURL(cfg, carrier)
	if err := launch(finalURL, appHostPort); err != nil {
		cleanup()
		if errors.Is(err, errLaunchAborted) {
			return nil
		}
		return err
	}

	m.stateMu.Lock()
	if isAborted(abortCh) {
		m.stateMu.Unlock()
		cleanup()
		return nil
	}
	m.activeSignature = sig
	m.activeCarrier = carrier
	if m.setupGen == setupGen {
		m.syncedLaunchKey = launchKey
	}
	m.stateMu.Unlock()
	return nil
}

func (m *Manager) prepareLaunchURL(cfg Config, carrier string) (finalURL, appHostPort, launchKey string, setupGen uint64) {
	launchKey = buildLaunchSyncKey(carrier, cfg)

	m.stateMu.Lock()
	setupGen = m.setupGen
	forceSetup := m.syncedLaunchKey == "" || m.syncedLaunchKey != launchKey
	m.stateMu.Unlock()

	finalURL, appHostPort = buildFinalURL(cfg, forceSetup)
	return finalURL, appHostPort, launchKey, setupGen
}

func (m *Manager) commitLaunchSync(launchKey string, setupGen uint64) {
	m.stateMu.Lock()
	if m.setupGen == setupGen {
		m.syncedLaunchKey = launchKey
	}
	m.stateMu.Unlock()
}

func (m *Manager) resolveCacheRoot(baseDir string) (string, error) {
	m.cacheDirMu.Lock()
	defer m.cacheDirMu.Unlock()

	if m.resolvedCacheDir != "" {
		return m.resolvedCacheDir, nil
	}

	var primaryErr error
	if baseDir != "" {
		primaryRoot := filepath.Join(baseDir, domain.WebCacheDir)
		if err := sys.ValidateDirWritable(primaryRoot); err == nil {
			m.resolvedCacheDir = primaryRoot
			return primaryRoot, nil
		} else {
			primaryErr = err
		}
	}

	if userCache, err := os.UserCacheDir(); err == nil && userCache != "" {
		fallbackRoot := filepath.Join(userCache, domain.FallbackCacheAppDir, domain.WebCacheDir)
		if err := sys.ValidateDirWritable(fallbackRoot); err == nil {
			m.resolvedCacheDir = fallbackRoot
			return fallbackRoot, nil
		} else if primaryErr == nil {
			primaryErr = err
		}
	}

	if primaryErr != nil {
		return "", primaryErr
	}
	return "", sys.ErrInvalidPath
}

func (m *Manager) tryReuseWindow(targetSig string) bool {
	if currSig := m.getActiveSignature(); currSig != "" && currSig != targetSig {
		m.cleanupSessions()
		return false
	}
	return m.tryWakeCachedWindow()
}

func (m *Manager) tryWakeCachedWindow() bool {
	hwnd := m.hwnd.Load()
	if hwnd == 0 {
		return false
	}

	if !sys.IsWindowVisible(hwnd) || sys.IsWindowHung(hwnd) {
		m.cleanupSessions()
		return false
	}

	sys.BringWindowToFront(hwnd)
	return true
}

func (m *Manager) cleanupSessions() {
	m.cleanupWebView2()
	m.cleanupChromium()
	m.clearActiveSession()
}

func (m *Manager) currentAbortCh() <-chan struct{} {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	if m.abortCh == nil {
		m.abortCh = make(chan struct{})
	}
	return m.abortCh
}

func isAborted(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (m *Manager) getActiveSignature() string {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.activeSignature
}

func (m *Manager) getActiveCarrier() string {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.activeCarrier
}

func (m *Manager) commitActiveSession(sig, carrier, launchKey string, setupGen uint64) {
	m.stateMu.Lock()
	m.activeSignature = sig
	m.activeCarrier = carrier
	if m.setupGen == setupGen {
		m.syncedLaunchKey = launchKey
	}
	m.stateMu.Unlock()
}

func (m *Manager) clearActiveSession() {
	m.stateMu.Lock()
	m.activeSignature = ""
	m.activeCarrier = ""
	m.stateMu.Unlock()
}

func (m *Manager) openSystemBrowser(finalURL string) error {
	if err := sys.ExecuteSystemCommand(`"` + finalURL + `"`); err != nil {
		return fmt.Errorf("启动系统浏览器失败: %w", err)
	}
	return nil
}

func (m *Manager) openCustomBrowserTab(browserPath, finalURL string) error {
	cmd := exec.Command(browserPath, finalURL)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动自定义浏览器失败: %w", err)
	}

	if cmd.Process != nil {
		sys.AllowSetForegroundWindow(uint32(cmd.Process.Pid))
		_ = cmd.Process.Release()
	}
	return nil
}

func resolveAppBrowser(baseDir string, customEnabled bool, customPath string) (browserPath, dirName string, err error) {
	if customEnabled {
		resolvedPath := fsutil.ResolvePath(customPath, baseDir)
		if !browser.IsExecutable(resolvedPath, "") {
			return "", "", fmt.Errorf("%w: %s", ErrInvalidBrowserPath, customPath)
		}
		if browser.IsChromium(resolvedPath, "") {
			return resolvedPath, browser.ResolveDataDir(customPath, baseDir), nil
		}
		slog.Warn("自定义浏览器不支持 App 模式，改用自动检测", "path", customPath)
	}

	browserPath, dirName = browser.DetectChromium()
	if browserPath == "" {
		return "", "", ErrBrowserNotFound
	}
	return browserPath, dirName, nil
}

func buildAppSignature(browserPath, dataDir string) string {
	cleanPath := strings.ToLower(filepath.Clean(strings.TrimSpace(browserPath)))
	cleanDir := strings.ToLower(strings.TrimSpace(dataDir))
	return fmt.Sprintf("%s|%s|%s", domain.WebOpenModeApp, cleanPath, cleanDir)
}

func buildLaunchSyncKey(carrier string, cfg Config) string {
	_, _, hostPort := parseAPIAddress(cfg.APIAddr)
	panel := "local:" + strings.ToLower(strings.Trim(cfg.UIName, "/"))
	if cfg.RemoteWebUI {
		panel = "remote:" + strings.ToLower(normalizeRemoteRawURL(cfg.RemoteWebUIURL))
	}
	return carrier + "\x00" + panel + "\x00" + hostPort + "\x00" + cfg.Secret
}

func buildProxyArgs(proxyPort string) []string {
	p := strings.TrimSpace(proxyPort)
	if p == "" || p == "0" {
		return nil
	}
	return []string{
		"--proxy-server=" + net.JoinHostPort(domain.LocalhostIP, p),
		"--proxy-bypass-list=127.0.0.1;localhost;<local>",
	}
}