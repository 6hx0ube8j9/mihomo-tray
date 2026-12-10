package webui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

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

type activeSession struct {
	signature string
	carrier   string
	proxyPort string
}

type launchPlan struct {
	finalURL    string
	appHostPort string
	launchKey   string
	setupGen    uint64
	forceSetup  bool
}

type Manager struct {
	debugPort       string
	isolatedExeName string
	session         activeSession
	syncedLaunchKey string
	setupGen        uint64
	isolatedPID     atomic.Uint32
	hwnd            atomic.Uintptr
	launchMu        sync.Mutex
	stateMu         sync.Mutex
	abortCh         chan struct{}

	wvMu  sync.RWMutex
	wv    webviewSession
	cache cacheStore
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

func (m *Manager) Reload(cfg Config) error {
	return m.runIfActive(func() error {
		if m.isProxyStale(cfg) {
			return m.relaunchLocked(cfg)
		}
		if wv := m.activeWebView(); wv != nil {
			return wv.Reload()
		}
		return m.reloadChromium()
	})
}

func (m *Manager) ReconcileProxy(cfg Config) error {
	return m.runIfActive(func() error {
		if !m.isProxyStale(cfg) {
			return nil
		}
		return m.relaunchLocked(cfg)
	})
}

func (m *Manager) Sync(cfg Config) error {
	return m.runIfActive(func() error {
		if m.tryNavigateInPlace(cfg) {
			return nil
		}
		return m.relaunchLocked(cfg)
	})
}

func (m *Manager) InvalidateSetup() {
	m.stateMu.Lock()
	m.setupGen++
	m.syncedLaunchKey = ""
	m.stateMu.Unlock()
}

func (m *Manager) IsActive() bool {
	isNativeActive := m.activeWebView() != nil
	return isNativeActive || m.isChromiumActive(isNativeActive)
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
	return m.cache.clear(baseDir)
}

func (m *Manager) runIfActive(fn func() error) error {
	if !m.launchMu.TryLock() {
		return nil
	}
	defer m.launchMu.Unlock()

	if !m.IsActive() {
		return nil
	}
	return fn()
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

func (m *Manager) relaunchLocked(cfg Config) error {
	m.cleanupSessions()
	return m.launchLocked(cfg, m.currentAbortCh())
}

func (m *Manager) isProxyStale(cfg Config) bool {
	return cfg.RemoteWebUI && m.sessionSnapshot().proxyPort != normalizeProxyPort(cfg.ProxyPort)
}

func (m *Manager) tryNavigateInPlace(cfg Config) bool {
	if m.isProxyStale(cfg) {
		return false
	}

	wv := m.activeWebView()
	sig, carrier, ok := m.resolveInPlaceTarget(cfg, wv)
	if !ok {
		return false
	}

	plan := m.prepareLaunchPlan(cfg, carrier)
	if plan.forceSetup {
		var err error
		if wv != nil {
			err = wv.Navigate(plan.finalURL)
		} else {
			err = m.navigateChromium(plan.finalURL)
		}
		if err != nil {
			slog.Warn("Web 面板原地跳转失败，回退重开", "err", err)
			return false
		}
	}

	m.commitActiveSession(sig, carrier, plan)
	return true
}

func (m *Manager) resolveInPlaceTarget(cfg Config, wv webviewSession) (sig, carrier string, ok bool) {
	mode := domain.NormalizeWebOpenMode(cfg.WebOpenMode)
	if mode == domain.WebOpenModeBrowser {
		return "", "", false
	}

	if wv != nil {
		if mode != domain.WebOpenModeWebView && mode != domain.WebOpenModeAuto {
			return "", "", false
		}
		return mode, domain.WebOpenModeWebView, true
	}

	if !m.isChromiumActive(false) {
		return "", "", false
	}

	sess := m.sessionSnapshot()
	switch mode {
	case domain.WebOpenModeApp:
		browserPath, dirName, err := resolveAppBrowser(cfg.BaseDir, cfg.CustomBrowserEnabled, strings.TrimSpace(cfg.CustomBrowserPath))
		if err != nil {
			return "", "", false
		}
		appSig := buildAppSignature(browserPath, dirName)
		if sess.carrier != appSig {
			return "", "", false
		}
		return appSig, appSig, true
	case domain.WebOpenModeAuto:
		if sess.signature != domain.WebOpenModeAuto || sess.carrier == "" {
			return "", "", false
		}
		return domain.WebOpenModeAuto, sess.carrier, true
	default:
		return "", "", false
	}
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
	plan := m.prepareLaunchPlan(cfg, carrier)
	if err := m.openCustomBrowserTab(resolvedPath, plan.finalURL); err != nil {
		return err
	}
	m.commitLaunchSync(plan)
	return nil
}

func (m *Manager) launchWebViewMode(cfg Config, abortCh <-chan struct{}) error {
	cacheRoot, err := m.cache.resolveRoot(cfg.BaseDir)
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
	cacheRoot, err := m.cache.resolveRoot(cfg.BaseDir)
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
	cacheRoot, err := m.cache.resolveRoot(cfg.BaseDir)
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
	plan := m.prepareLaunchPlan(cfg, domain.WebOpenModeBrowser+"|system")
	if err := m.openSystemBrowser(plan.finalURL); err != nil {
		return err
	}
	m.commitLaunchSync(plan)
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

	plan := m.prepareLaunchPlan(cfg, carrier)
	if err := launch(plan.finalURL, plan.appHostPort); err != nil {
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
	m.session = activeSession{
		signature: sig,
		carrier:   carrier,
		proxyPort: normalizeProxyPort(cfg.ProxyPort),
	}
	if m.setupGen == plan.setupGen {
		m.syncedLaunchKey = plan.launchKey
	}
	m.stateMu.Unlock()
	return nil
}

func (m *Manager) prepareLaunchPlan(cfg Config, carrier string) launchPlan {
	launchKey := buildLaunchSyncKey(carrier, cfg)

	m.stateMu.Lock()
	setupGen := m.setupGen
	forceSetup := m.syncedLaunchKey == "" || m.syncedLaunchKey != launchKey
	m.stateMu.Unlock()

	finalURL, appHostPort := buildFinalURL(cfg, forceSetup)
	return launchPlan{
		finalURL:    finalURL,
		appHostPort: appHostPort,
		launchKey:   launchKey,
		setupGen:    setupGen,
		forceSetup:  forceSetup,
	}
}

func (m *Manager) commitLaunchSync(plan launchPlan) {
	m.stateMu.Lock()
	if m.setupGen == plan.setupGen {
		m.syncedLaunchKey = plan.launchKey
	}
	m.stateMu.Unlock()
}

func (m *Manager) tryReuseWindow(targetSig string) bool {
	if currSig := m.sessionSnapshot().signature; currSig != "" && currSig != targetSig {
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

func (m *Manager) activeWebView() webviewSession {
	m.wvMu.RLock()
	defer m.wvMu.RUnlock()
	return m.wv
}

func (m *Manager) sessionSnapshot() activeSession {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.session
}

func (m *Manager) commitActiveSession(sig, carrier string, plan launchPlan) {
	m.stateMu.Lock()
	m.session.signature = sig
	m.session.carrier = carrier
	if m.setupGen == plan.setupGen {
		m.syncedLaunchKey = plan.launchKey
	}
	m.stateMu.Unlock()
}

func (m *Manager) clearActiveSession() {
	m.stateMu.Lock()
	m.session = activeSession{}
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

func normalizeProxyPort(proxyPort string) string {
	p := strings.TrimSpace(proxyPort)
	if p == "" || p == "0" {
		return ""
	}
	return p
}

func buildProxyArgs(proxyPort string) []string {
	p := normalizeProxyPort(proxyPort)
	if p == "" {
		return nil
	}
	return []string{
		"--proxy-server=" + net.JoinHostPort(domain.LocalhostIP, p),
		"--proxy-bypass-list=127.0.0.1;localhost;<local>",
	}
}