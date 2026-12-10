//go:build windows

package webui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"mihomo-tray/internal/sys"
)

const (
	browserDiskCacheBytes    = "33554432"
	wndClassChromiumPrefix   = "Chrome_WidgetWin"
	chromiumInitTimeout      = 30 * time.Second
	defaultChromiumPrefsJSON = `{"translate":{"enabled":false},"credentials_enable_service":false,"profile":{"password_manager_enabled":false},"autofill":{"profile_enabled":false,"credit_card_enabled":false}}`
)

var ghostCharReplacer = strings.NewReplacer(
	"\u200b", "", "\u200c", "", "\u200d", "",
	"\u200e", "", "\u200f", "", "\ufeff", "", "\u00a0", " ",
)

var standardBrowserSuffixes = []string{
	"google chrome", "microsoft edge", "msedge",
	"brave", "vivaldi", "opera", "chromium",
}

func (m *Manager) launchChromiumApp(cfg Config, cacheRoot, browserPath, dataDirName, finalURL, appHostPort string, abortCh <-chan struct{}) error {
	if browserPath == "" || dataDirName == "" {
		return ErrBrowserNotFound
	}
	if isAborted(abortCh) {
		return errLaunchAborted
	}

	safeDebugPort := m.prepareDebugPort()
	if m.tryAttachExistingWindow(safeDebugPort, appHostPort, abortCh) {
		return nil
	}

	return m.startBrowserProcess(cfg, cacheRoot, browserPath, dataDirName, finalURL, safeDebugPort, appHostPort, abortCh)
}

func (m *Manager) activeChromiumDebugPort() string {
	pid := m.isolatedPID.Load()
	if pid == 0 {
		return ""
	}

	m.stateMu.Lock()
	debugPort := m.debugPort
	exeName := m.isolatedExeName
	m.stateMu.Unlock()

	if debugPort == "" || !m.isChromiumProcessAlive(pid, exeName, debugPort) {
		return ""
	}
	return debugPort
}

func (m *Manager) reloadChromium() error {
	debugPort := m.activeChromiumDebugPort()
	if debugPort == "" {
		return nil
	}
	return reloadCDPPageTargets(debugPort)
}

func (m *Manager) navigateChromium(targetURL string) error {
	debugPort := m.activeChromiumDebugPort()
	if debugPort == "" {
		return nil
	}
	return navigateCDPPageTargets(debugPort, targetURL)
}

func (m *Manager) isChromiumActive(hasNative bool) bool {
	pid := m.isolatedPID.Load()
	if pid == 0 {
		return false
	}

	m.stateMu.Lock()
	exeName := m.isolatedExeName
	debugPort := m.debugPort
	m.stateMu.Unlock()

	if m.isChromiumProcessAlive(pid, exeName, debugPort) {
		return true
	}

	if m.isolatedPID.CompareAndSwap(pid, 0) {
		if !hasNative {
			m.hwnd.Store(0)
		}
		m.stateMu.Lock()
		if m.debugPort == debugPort {
			m.debugPort = ""
			m.isolatedExeName = ""
		}
		if !hasNative {
			m.activeSignature = ""
			m.activeCarrier = ""
		}
		m.stateMu.Unlock()
	}
	return false
}

func (m *Manager) cleanupChromium() {
	m.stateMu.Lock()
	safeDebugPort := m.debugPort
	exeName := m.isolatedExeName
	m.debugPort = ""
	m.isolatedExeName = ""
	m.stateMu.Unlock()

	pid := m.isolatedPID.Swap(0)
	hadWindow := m.hwnd.Swap(0) != 0

	var targetPID uint32
	if safeDebugPort != "" {
		targetPID = sys.FindTCPListenerPID(safeDebugPort)
		if targetPID != 0 {
			if actualExe := sys.ProcessExeName(targetPID); actualExe != "" {
				exeName = actualExe
			}
			closeAllCDPTargets(safeDebugPort)
		}
	}
	if targetPID == 0 && !hadWindow && pid != 0 && exeName != "" {
		targetPID = pid
	}
	if targetPID == 0 {
		return
	}

	for i := 0; i < 15; i++ {
		if !sys.IsPidRunning(targetPID, exeName) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}

	if sys.IsPidRunning(targetPID, exeName) {
		sys.HardKill(targetPID)
	}
}

func (m *Manager) prepareDebugPort() string {
	m.stateMu.Lock()
	port := m.debugPort
	m.stateMu.Unlock()

	if port != "" && (sys.FindTCPListenerPID(port) == 0 || !isCDPAlive(port)) {
		port = ""
	}

	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	if port == "" {
		m.debugPort = allocateCDPPort()
	} else {
		m.debugPort = port
	}
	return m.debugPort
}

func (m *Manager) tryAttachExistingWindow(debugPort, appHostPort string, abortCh <-chan struct{}) bool {
	if isAborted(abortCh) || sys.FindTCPListenerPID(debugPort) == 0 {
		return false
	}

	targetID, targetTitle, found := findCDPPageTarget(debugPort)
	if !found {
		return false
	}
	_ = activateCDPTarget(debugPort, targetID)

	return m.waitForWindow(debugPort, appHostPort, targetTitle, m.isolatedPID.Load(), nil, abortCh) == nil
}

func (m *Manager) startBrowserProcess(cfg Config, cacheRoot, browserPath, dataDirName, finalURL, debugPort, appHostPort string, abortCh <-chan struct{}) error {
	if isAborted(abortCh) {
		return errLaunchAborted
	}

	userDataDir := filepath.Join(cacheRoot, dataDirName)
	if err := os.MkdirAll(userDataDir, 0755); err != nil {
		return fmt.Errorf("创建浏览器缓存目录失败: %w", err)
	}
	seedChromiumPreferences(userDataDir)

	exeName := filepath.Base(browserPath)
	args := buildBrowserArgs(cfg, userDataDir, finalURL, debugPort)
	cmd := exec.Command(browserPath, args...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动浏览器进程失败: %w", err)
	}

	mainPID := uint32(cmd.Process.Pid)
	m.stateMu.Lock()
	m.isolatedExeName = exeName
	m.stateMu.Unlock()
	m.isolatedPID.Store(mainPID)
	sys.AllowSetForegroundWindow(0)

	exitCh := make(chan error, 1)
	go func() {
		exitCh <- cmd.Wait()
	}()

	err := m.waitForWindow(debugPort, appHostPort, "", mainPID, exitCh, abortCh)
	if err == nil {
		return nil
	}

	realPID := m.isolatedPID.Swap(0)
	m.hwnd.Store(0)
	m.stateMu.Lock()
	realExeName := m.isolatedExeName
	if m.debugPort == debugPort {
		m.debugPort = ""
		m.isolatedExeName = ""
	}
	m.stateMu.Unlock()

	if realExeName == "" {
		realExeName = exeName
	}
	if realPID != 0 && realPID != mainPID && sys.IsPidRunning(realPID, realExeName) {
		sys.HardKill(realPID)
	}
	if sys.IsPidRunning(mainPID, exeName) {
		sys.HardKill(mainPID)
	}

	return err
}

func (m *Manager) waitForWindow(debugPort, appHostPort, targetTitle string, mainPID uint32, exitCh <-chan error, abortCh <-chan struct{}) error {
	browserPID := mainPID
	pidResolved := false
	var activatedTargetID string

	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()

	timer := time.NewTimer(chromiumInitTimeout)
	defer timer.Stop()

	for {
		select {
		case <-abortCh:
			return errLaunchAborted

		case err, ok := <-exitCh:
			if !ok {
				exitCh = nil
				continue
			}
			if err != nil {
				return fmt.Errorf("浏览器进程异常退出: %w", err)
			}
			exitCh = nil

		case <-timer.C:
			return fmt.Errorf("等待浏览器窗口超时 (%s): %w", chromiumInitTimeout, context.DeadlineExceeded)

		case <-ticker.C:
			if isAborted(abortCh) {
				return errLaunchAborted
			}

			if !pidResolved {
				if livePID := sys.FindTCPListenerPID(debugPort); livePID != 0 {
					browserPID = livePID
					m.syncIsolatedProcess(debugPort, livePID)
					pidResolved = true
				}
			}

			var liveTargetID, liveTitle string
			var isLive bool
			if pidResolved {
				liveTargetID, liveTitle, isLive = findCDPPageTarget(debugPort)
				if isLive && liveTargetID != "" && liveTargetID != activatedTargetID {
					_ = activateCDPTarget(debugPort, liveTargetID)
					activatedTargetID = liveTargetID
				}
			}

			titleToSearch := liveTitle
			if titleToSearch == "" {
				titleToSearch = targetTitle
			}

			if isLive || titleToSearch != "" || browserPID != 0 {
				if m.findAndFocusWindow(titleToSearch, appHostPort, browserPID) {
					return nil
				}
			}
		}
	}
}

func (m *Manager) findAndFocusWindow(targetTitle, appHostPort string, targetPID uint32) bool {
	exactTitle := strings.TrimSpace(targetTitle)
	fallbackAnchor := strings.ToLower(strings.TrimSpace(appHostPort))

	var pendingPIDHwnd uintptr

	targetHwnd := sys.FindTopWindow(func(info sys.WindowInfo) bool {
		if !sys.IsWindowVisible(info.Hwnd) || !strings.HasPrefix(info.ClassName, wndClassChromiumPrefix) || info.Title == "" {
			return false
		}

		titleLower := strings.ToLower(info.Title)
		isTitleHit := exactTitle != "" && info.Title == exactTitle
		isAnchorHit := fallbackAnchor != "" && strings.Contains(titleLower, fallbackAnchor)

		if targetPID != 0 {
			if info.Pid == targetPID {
				if isTitleHit || isAnchorHit {
					return true
				}
				if pendingPIDHwnd == 0 {
					pendingPIDHwnd = info.Hwnd
				}
			}
			return false
		}

		if isStandardBrowserWindow(titleLower) {
			return false
		}
		return isTitleHit || isAnchorHit
	})

	if targetHwnd == 0 {
		targetHwnd = pendingPIDHwnd
	}

	if targetHwnd != 0 {
		m.hwnd.Store(targetHwnd)
		sys.BringWindowToFront(targetHwnd)
		return true
	}
	return false
}

func (m *Manager) syncIsolatedProcess(debugPort string, livePID uint32) {
	if livePID == 0 {
		return
	}
	actualExe := sys.ProcessExeName(livePID)

	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	if debugPort != "" && m.debugPort != debugPort {
		return
	}
	m.isolatedPID.Store(livePID)
	if actualExe != "" {
		m.isolatedExeName = actualExe
	}
}

func (m *Manager) isChromiumProcessAlive(pid uint32, exeName, debugPort string) bool {
	if debugPort != "" {
		if livePID := sys.FindTCPListenerPID(debugPort); livePID != 0 {
			if livePID != pid {
				m.syncIsolatedProcess(debugPort, livePID)
			}
			return true
		}
		if m.hwnd.Load() != 0 {
			return false
		}
	}
	return exeName != "" && sys.IsPidRunning(pid, exeName)
}

func seedChromiumPreferences(userDataDir string) {
	defaultDir := filepath.Join(userDataDir, "Default")
	if err := os.MkdirAll(defaultDir, 0755); err != nil {
		return
	}

	prefsPath := filepath.Join(defaultDir, "Preferences")
	f, err := os.OpenFile(prefsPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return
	}
	_, writeErr := f.WriteString(defaultChromiumPrefsJSON)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(prefsPath)
	}
}

func buildBrowserArgs(cfg Config, userDataDir, finalURL, debugPort string) []string {
	winW, winH, winX, winY := calculateWindowBounds()

	args := []string{
		"--app=" + finalURL,
		"--remote-debugging-port=" + debugPort,
		"--user-data-dir=" + userDataDir,
		"--window-size=" + strconv.Itoa(winW) + "," + strconv.Itoa(winH),
		"--window-position=" + strconv.Itoa(winX) + "," + strconv.Itoa(winY),
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--hide-crash-restore-bubble",
		"--disable-notifications",
		"--disable-search-engine-choice-screen",
		"--disk-cache-size=" + browserDiskCacheBytes,
	}

	args = append(args, buildProxyArgs(cfg.ProxyPort)...)
	return args
}

func isStandardBrowserWindow(title string) bool {
	clean := ghostCharReplacer.Replace(strings.ToLower(title))
	clean = strings.TrimSpace(clean)
	for _, suffix := range standardBrowserSuffixes {
		if strings.HasSuffix(clean, suffix) {
			return true
		}
	}
	return false
}