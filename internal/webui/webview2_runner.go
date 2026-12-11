//go:build windows

package webui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/sys"
)

const (
	appIconResourceID         = 1
	webViewCacheDirName       = "webview2"
	webviewInitTimeout        = 30 * time.Second
	webviewCloseWaitTimeout   = 2 * time.Second
	webviewStateRetryTimeout  = 4 * time.Second
	webviewStateRetryInterval = 200 * time.Millisecond

	hresultInvalidState = 0x8007139F // ERROR_INVALID_STATE (旧进程尚未释放目录或启动参数冲突)
	hresultFileCorrupt  = 0x80070570 // ERROR_FILE_CORRUPT
	hresultCRC          = 0x80070017 // ERROR_CRC
)

var (
	wv2CheckOnce    sync.Once
	wv2Available    bool
	wv2Broken       atomic.Bool
	wv2CacheCleaned atomic.Bool
)

func resetWebViewRecoveryState() {
	wv2Broken.Store(false)
	wv2CacheCleaned.Store(false)
}

func (m *Manager) launchWebView2(cfg Config, cacheRoot, finalURL string, abortCh <-chan struct{}) error {
	if isAborted(abortCh) {
		return errLaunchAborted
	}
	if !isWebView2Available() {
		return ErrWebView2Unavailable
	}
	if cfg.WebOpenMode != domain.WebOpenModeWebView && wv2Broken.Load() {
		return ErrWebView2Unavailable
	}

	userDataDir := filepath.Join(cacheRoot, webViewCacheDirName)
	if err := os.MkdirAll(userDataDir, 0755); err != nil {
		return fmt.Errorf("创建 WebView2 缓存目录失败: %w", err)
	}

	initCh := make(chan error, 1)
	var aborted atomic.Bool

	go func() {
		done := make(chan struct{})
		defer close(done)

		var adapter *webviewAdapter
		var hwnd uintptr

		defer func() {
			if r := recover(); r != nil {
				slog.Error("WebView2 运行崩溃", "panic", r, "stack", string(debug.Stack()))
				wv2Broken.Store(true)
				if hwnd != 0 {
					sys.HideWindow(hwnd)
				}
				select {
				case initCh <- fmt.Errorf("WebView2 运行崩溃: %v", r):
				default:
				}
			}
		}()

		defer func() {
			if adapter != nil {
				adapter.Destroy()
			}
		}()

		winW, winH := calculateWindowSize()
		additionalArgs := strings.Join(buildProxyArgs(cfg.ProxyPort), " ")

		w, err := createWebViewWithRetry(webview2.WebViewOptions{
			AutoFocus:                  true,
			DataPath:                   userDataDir,
			AdditionalBrowserArguments: additionalArgs,
			WindowOptions: webview2.WindowOptions{
				Title:    domain.AppName,
				Width:    uint(winW),
				Height:   uint(winH),
				IconId:   appIconResourceID,
				Center:   true,
				DarkMode: cfg.IsDark,
			},
		}, &aborted, abortCh)
		if err != nil {
			if errors.Is(err, errLaunchAborted) {
				select {
				case initCh <- errLaunchAborted:
				default:
				}
				return
			}
			if !aborted.Load() && !isAborted(abortCh) && !isInvalidStateError(err) {
				wv2Broken.Store(true)
				cleanCorruptWebViewCache(userDataDir, err)
			}
			select {
			case initCh <- fmt.Errorf("WebView2 初始化失败: %w", err):
			default:
			}
			return
		}

		hwnd = uintptr(w.Window())
		adapter = &webviewAdapter{w: w, hwnd: hwnd, done: done}

		m.wvMu.Lock()
		stale := isAborted(abortCh)
		if aborted.Load() || stale {
			m.wvMu.Unlock()
			if stale {
				select {
				case initCh <- errLaunchAborted:
				default:
				}
			}
			sys.HideWindow(hwnd)
			adapter.Destroy()
			w.Run()
			return
		}
		oldWV := m.wv
		m.hwnd.Store(hwnd)
		m.wv = adapter
		wv2Broken.Store(false)
		m.wvMu.Unlock()

		if oldWV != nil {
			oldWV.Destroy()
		}

		defer func() {
			m.hwnd.CompareAndSwap(hwnd, 0)
			m.wvMu.Lock()
			if m.wv == adapter {
				m.wv = nil
			}
			m.wvMu.Unlock()
		}()

		w.SetProcessFailedHandler(func(ev webview2.ProcessFailedEvent) {
			if ev.IsFatal {
				slog.Error("WebView2 进程异常退出", "err", ev.Err())
				adapter.Destroy()
				return
			}
			slog.Warn("WebView2 子进程异常", "err", ev.Err())
		})

		w.Navigate(finalURL)

		select {
		case initCh <- nil:
		default:
		}

		w.Run()
		adapter.destroyed.Store(true)
	}()

	initTimer := time.NewTimer(webviewInitTimeout)
	defer initTimer.Stop()

	select {
	case err := <-initCh:
		return err

	case <-abortCh:
		m.abortPendingWebView(&aborted)
		return errLaunchAborted

	case <-initTimer.C:
		m.abortPendingWebView(&aborted)
		return fmt.Errorf("WebView2 启动超时 (%s): %w", webviewInitTimeout, context.DeadlineExceeded)
	}
}

func createWebViewWithRetry(opts webview2.WebViewOptions, aborted *atomic.Bool, abortCh <-chan struct{}) (webview2.WebView, error) {
	deadline := time.Now().Add(webviewStateRetryTimeout)
	for {
		w, err := webview2.NewWithOptionsErr(opts)
		if err == nil || !isInvalidStateError(err) {
			return w, err
		}
		if aborted.Load() || isAborted(abortCh) || time.Now().After(deadline) {
			return nil, err
		}

		timer := time.NewTimer(webviewStateRetryInterval)
		select {
		case <-abortCh:
			timer.Stop()
			return nil, errLaunchAborted
		case <-timer.C:
		}
	}
}

func (m *Manager) abortPendingWebView(aborted *atomic.Bool) {
	m.wvMu.Lock()
	aborted.Store(true)
	staleWV := m.wv
	m.wv = nil
	m.wvMu.Unlock()

	if staleWV != nil {
		if adapter, ok := staleWV.(*webviewAdapter); ok && adapter.hwnd != 0 {
			m.hwnd.CompareAndSwap(adapter.hwnd, 0)
			sys.HideWindow(adapter.hwnd)
		}
		staleWV.Destroy()
	}
}

func (m *Manager) cleanupWebView2() {
	m.wvMu.Lock()
	wv := m.wv
	m.wv = nil
	m.wvMu.Unlock()

	if wv == nil {
		return
	}
	adapter, ok := wv.(*webviewAdapter)
	if ok && adapter.hwnd != 0 {
		m.hwnd.CompareAndSwap(adapter.hwnd, 0)
	}
	wv.Destroy()

	if ok && adapter.done != nil {
		timer := time.NewTimer(webviewCloseWaitTimeout)
		defer timer.Stop()
		select {
		case <-adapter.done:
		case <-timer.C:
			slog.Warn("等待 WebView2 窗口关闭超时")
		}
	}
}

type webviewAdapter struct {
	w         webview2.WebView
	hwnd      uintptr
	done      chan struct{}
	destroyed atomic.Bool
}

func (a *webviewAdapter) Destroy() {
	if !a.destroyed.CompareAndSwap(false, true) {
		return
	}
	if a.hwnd != 0 && sys.IsWindowHung(a.hwnd) {
		slog.Warn("WebView2 窗口无响应", "hwnd", a.hwnd)
		sys.HideWindow(a.hwnd)
	}
	if a.w != nil {
		a.w.Destroy()
	}
}

func (a *webviewAdapter) SetDarkMode(isDark bool) {
	if !a.destroyed.Load() && a.w != nil {
		a.w.SetDarkMode(isDark)
	}
}

func (a *webviewAdapter) dispatch(fn func(webview2.WebView)) error {
	if a.destroyed.Load() || a.w == nil {
		return nil
	}
	if a.hwnd != 0 && sys.IsWindowHung(a.hwnd) {
		return fmt.Errorf("WebView2 窗口无响应 (hwnd=%d)", a.hwnd)
	}
	a.w.Dispatch(func() {
		if !a.destroyed.Load() && a.w != nil {
			fn(a.w)
		}
	})
	return nil
}

func (a *webviewAdapter) Reload() error {
	return a.dispatch(func(w webview2.WebView) {
		w.Eval("window.location.reload()")
	})
}

func (a *webviewAdapter) Navigate(targetURL string) error {
	return a.dispatch(func(w webview2.WebView) {
		w.Navigate(targetURL)
	})
}

func isWebView2Available() bool {
	wv2CheckOnce.Do(func() {
		v, err := webviewloader.GetInstalledVersion()
		wv2Available = (err == nil && v != "")
	})
	return wv2Available
}

func cleanCorruptWebViewCache(userDataDir string, initErr error) {
	if !isCorruptCacheError(initErr) {
		return
	}
	if !wv2CacheCleaned.CompareAndSwap(false, true) {
		return
	}

	cleanDir := filepath.Clean(userDataDir)
	if cleanDir == "" || cleanDir == "." || filepath.Dir(cleanDir) == cleanDir || filepath.Base(cleanDir) != webViewCacheDirName {
		return
	}

	slog.Warn("清理损坏的 WebView2 缓存", "path", cleanDir)
	_ = os.RemoveAll(cleanDir)
}

func isInvalidStateError(err error) bool {
	code, ok := webview2.HRESULTCode(err)
	return ok && code == hresultInvalidState
}

func isCorruptCacheError(err error) bool {
	code, ok := webview2.HRESULTCode(err)
	if !ok {
		return false
	}
	switch code {
	case hresultFileCorrupt, hresultCRC:
		return true
	default:
		return false
	}
}
