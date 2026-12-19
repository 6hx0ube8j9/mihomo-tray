package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/fsutil"
	"mihomo-tray/internal/netutil"
)

// debugLogFullURL controls whether to emit DEBUG logs with full unredacted subscription URLs.
// Requires app_log_level="debug" to take effect.
const debugLogFullURL = false

const (
	RemoteFetchTimeout       = 20 * time.Second
	proxyFetchTimeout        = 8 * time.Second
	proxyTLSHandshakeTimeout = 5 * time.Second
	remoteRetryInterval      = 1 * time.Second
	proxyMaxAttempts         = 2
	directMaxAttempts        = 3
	directFallbackAttempts   = 2
)

type FetchResult struct {
	TempPath           string
	Upload             int64
	Download           int64
	Total              int64
	Expire             int64
	UsedDirectFallback bool
}

var ErrRemoteHTML = errors.New("订阅返回内容为 HTML 网页")

type RemoteStatusError struct {
	StatusCode int
}

func (e *RemoteStatusError) Error() string {
	return fmt.Sprintf("订阅服务器返回 HTTP %d", e.StatusCode)
}

type nonFallbackError struct {
	err error
}

func (e *nonFallbackError) Error() string { return e.err.Error() }
func (e *nonFallbackError) Unwrap() error { return e.err }

type fetchOptions struct {
	profilePath   string
	via           string
	proxyFunc     func(*http.Request) (*url.URL, error)
	timeout       time.Duration
	tlsTimeout    time.Duration
	maxAttempts   int
	stopOnTimeout bool
}

func unwrapNetError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Err != nil {
			return urlErr.Err
		}
		return errors.New("网络请求失败")
	}
	return err
}

func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func shouldFallbackToDirect(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}

	var nfErr *nonFallbackError
	if errors.As(err, &nfErr) {
		return false
	}

	var statusErr *RemoteStatusError
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode >= 500 ||
			statusErr.StatusCode == http.StatusForbidden ||
			statusErr.StatusCode == http.StatusProxyAuthRequired
	}

	return true
}

func (m *Manager) FetchRemoteProfile(ctx context.Context, targetRelPath, subURL, proxyPort string) (*FetchResult, error) {
	normalizedURL, ok := netutil.NormalizeHTTPURL(subURL)
	if !ok {
		return nil, &nonFallbackError{err: errors.New("无效的订阅链接")}
	}
	subURL = normalizedURL
	proxyPort = strings.TrimSpace(proxyPort)

	if proxyPort != "" {
		if proxyURL, err := url.Parse("http://127.0.0.1:" + proxyPort); err == nil {
			res, proxyErr := m.fetchWithOptions(ctx, subURL, fetchOptions{
				profilePath:   targetRelPath,
				via:           "proxy",
				proxyFunc:     http.ProxyURL(proxyURL),
				timeout:       proxyFetchTimeout,
				tlsTimeout:    proxyTLSHandshakeTimeout,
				maxAttempts:   proxyMaxAttempts,
				stopOnTimeout: true,
			})
			if proxyErr == nil {
				return res, nil
			}
			if !shouldFallbackToDirect(ctx, proxyErr) {
				return nil, proxyErr
			}

			slog.Debug("代理拉取失败，尝试直连", "path", targetRelPath, "err", proxyErr)

			directRes, directErr := m.fetchWithOptions(ctx, subURL, fetchOptions{
				profilePath: targetRelPath,
				via:         "direct",
				proxyFunc:   nil,
				timeout:     RemoteFetchTimeout,
				maxAttempts: directFallbackAttempts,
			})
			if directErr == nil {
				directRes.UsedDirectFallback = true
				return directRes, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}

			if proxyErr.Error() == directErr.Error() {
				return nil, fmt.Errorf("代理与直连均失败: %w", directErr)
			}
			return nil, fmt.Errorf("代理与直连均失败 (代理: %v): %w", proxyErr, directErr)
		}
		slog.Warn("代理端口无效，改用直连", "path", targetRelPath, "port", proxyPort)
	}

	return m.fetchWithOptions(ctx, subURL, fetchOptions{
		profilePath: targetRelPath,
		via:         "direct",
		proxyFunc:   http.ProxyFromEnvironment,
		timeout:     RemoteFetchTimeout,
		maxAttempts: directMaxAttempts,
	})
}

func (m *Manager) fetchWithOptions(ctx context.Context, subURL string, opts fetchOptions) (*FetchResult, error) {
	if opts.maxAttempts < 1 {
		opts.maxAttempts = 1
	}

	if debugLogFullURL {
		slog.Debug("发起订阅请求", "path", opts.profilePath, "via", opts.via, "url", subURL)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.Proxy = opts.proxyFunc
	if opts.tlsTimeout > 0 {
		transport.TLSHandshakeTimeout = opts.tlsTimeout
	}

	client := &http.Client{
		Timeout:   opts.timeout,
		Transport: transport,
	}

	var resp *http.Response
	var reqErr error

	for i := 0; i < opts.maxAttempts; i++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, subURL, nil)
		if err != nil {
			return nil, &nonFallbackError{err: fmt.Errorf("无效的订阅链接: %w", unwrapNetError(err))}
		}

		req.Header.Set("User-Agent", domain.DefaultUserAgent)
		req.Header.Set("Accept", "application/yaml, text/yaml, text/plain, */*")
		req.Header.Set("Connection", "keep-alive")

		resp, reqErr = client.Do(req)
		if ctx.Err() != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			return nil, ctx.Err()
		}
		if reqErr == nil && resp.StatusCode < 500 {
			break
		}

		if reqErr != nil && resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
			resp = nil
		}

		if opts.stopOnTimeout && reqErr != nil && isTimeoutError(reqErr) {
			break
		}

		if i < opts.maxAttempts-1 {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
				resp = nil
			}

			timer := time.NewTimer(remoteRetryInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
	}

	if reqErr != nil {
		return nil, unwrapNetError(reqErr)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, &RemoteStatusError{StatusCode: resp.StatusCode}
	}

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/html") {
		return nil, ErrRemoteHTML
	}

	tmpName, err := fsutil.SaveTempWithLimit(m.ProfilesDirAbs(), "sub_*.tmp", resp.Body, domain.MaxProfileBytes)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, fsutil.ErrSizeLimitExceeded) {
			return nil, &nonFallbackError{err: err}
		}
		return nil, err
	}

	res := &FetchResult{TempPath: tmpName}

	if userInfo := resp.Header.Get("subscription-userinfo"); userInfo != "" {
		for _, part := range strings.Split(userInfo, ";") {
			kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
			if len(kv) == 2 {
				val, _ := strconv.ParseInt(kv[1], 10, 64)
				switch strings.ToLower(kv[0]) {
				case "upload":
					res.Upload = val
				case "download":
					res.Download = val
				case "total":
					res.Total = val
				case "expire":
					res.Expire = val
				}
			}
		}
	}

	return res, nil
}

func (m *Manager) CommitRemoteProfile(tempPath string, targetRelPath string, item domain.ProfileItem, requireExists bool) error {
	m.ioMu.Lock()
	defer m.ioMu.Unlock()

	m.mu.RLock()
	foundIdx := -1
	for i, p := range m.data.Profiles.Items {
		if p.Path == item.Path {
			foundIdx = i
			break
		}
	}
	itemCount := len(m.data.Profiles.Items)
	m.mu.RUnlock()

	if requireExists {
		if foundIdx < 0 {
			return ErrProfileNotFound
		}
	} else {
		if foundIdx >= 0 {
			return ErrProfileNameConflict
		}
		if itemCount >= domain.MaxProfileCount {
			return ErrProfileLimitExceeded
		}
	}

	targetAbs := m.GetProfileAbsPath(targetRelPath)
	if err := fsutil.ReplaceAtomic(tempPath, targetAbs); err != nil {
		return fmt.Errorf("更新配置失败: %w", err)
	}

	m.mu.Lock()
	idx := -1
	for i, p := range m.data.Profiles.Items {
		if p.Path == item.Path {
			idx = i
			break
		}
	}
	if requireExists {
		if idx < 0 {
			m.mu.Unlock()
			return ErrProfileNotFound
		}
		m.data.Profiles.Items[idx] = item
	} else {
		if idx >= 0 {
			m.mu.Unlock()
			return ErrProfileNameConflict
		}
		if len(m.data.Profiles.Items) >= domain.MaxProfileCount {
			m.mu.Unlock()
			return ErrProfileLimitExceeded
		}
		m.data.Profiles.Items = append(m.data.Profiles.Items, item)
	}
	m.mu.Unlock()

	m.flushIOLocked()
	return nil
}
