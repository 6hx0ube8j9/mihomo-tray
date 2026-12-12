package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Microsoft/go-winio"
)

const (
	MaxAPIResponseSize = 5 * 1024 * 1024
	pipeDialTimeout    = 2 * time.Second
	defaultAPITimeout  = 10 * time.Second
	reloadAPITimeout   = 50 * time.Second
)

type APIClient struct {
	httpClient *http.Client
}

type APIError struct {
	StatusCode int
	Message    string
}

type KernelStatus struct {
	Mode         string `json:"mode"`
	LogLevel     string `json:"log-level"`
	AllowLan     *bool  `json:"allow-lan"`
	UnifiedDelay *bool  `json:"unified-delay"`
	MixedPort    *int   `json:"mixed-port"`
	Port         *int   `json:"port"`
	SocksPort    *int   `json:"socks-port"`
	Tun          struct {
		Enable bool   `json:"enable"`
		Device string `json:"device"`
	} `json:"tun"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("[%d] %s", e.StatusCode, e.Message)
}

func NewAPIClient(pipePath string) *APIClient {
	return &APIClient{
		httpClient: &http.Client{
			Transport: &http.Transport{
				Proxy: nil,
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					dialCtx, cancel := context.WithTimeout(ctx, pipeDialTimeout)
					defer cancel()
					return winio.DialPipeContext(dialCtx, pipePath)
				},
				MaxIdleConns:        100,
				MaxIdleConnsPerHost: 100,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}
}

func withDefaultTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

func (c *APIClient) CloseIdleConnections() {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.CloseIdleConnections()
}

func (c *APIClient) Ping(ctx context.Context) error {
	reqCtx, cancel := withDefaultTimeout(ctx, defaultAPITimeout)
	defer cancel()

	_, err := c.DoRequest(reqCtx, http.MethodGet, "/version", nil)
	return err
}

func (c *APIClient) UpdatePorts(ctx context.Context, mixed, socks, httpPort int) error {
	return c.SyncConfigToKernel(ctx, map[string]any{
		"mixed-port": mixed,
		"socks-port": socks,
		"port":       httpPort,
	})
}

func (c *APIClient) UpdateTun(ctx context.Context, enable bool, device string) error {
	tun := map[string]any{"enable": enable}
	if device != "" {
		tun["device"] = device
	}
	return c.SyncConfigToKernel(ctx, map[string]any{"tun": tun})
}

func (c *APIClient) UpdateMode(ctx context.Context, mode string) error {
	return c.SyncConfigToKernel(ctx, map[string]any{"mode": mode})
}

func (c *APIClient) UpdateAllowLan(ctx context.Context, enable bool) error {
	return c.SyncConfigToKernel(ctx, map[string]any{"allow-lan": enable})
}

func (c *APIClient) ForceReloadKernel(ctx context.Context, yamlPayload string) error {
	reqCtx, cancel := withDefaultTimeout(ctx, reloadAPITimeout)
	defer cancel()

	_, err := c.DoRequest(reqCtx, http.MethodPut, "/configs?force=true", map[string]any{
		"payload": yamlPayload,
	})
	return err
}

func (c *APIClient) RestartKernel(ctx context.Context) error {
	reqCtx, cancel := withDefaultTimeout(ctx, defaultAPITimeout)
	defer cancel()

	_, err := c.DoRequest(reqCtx, http.MethodPost, "/restart", nil)
	if err == nil {
		c.CloseIdleConnections()
	}
	return err
}

func (c *APIClient) SyncConfigToKernel(ctx context.Context, payload map[string]any) error {
	reqCtx, cancel := withDefaultTimeout(ctx, defaultAPITimeout)
	defer cancel()

	_, err := c.DoRequest(reqCtx, http.MethodPatch, "/configs", payload)
	return err
}

func (c *APIClient) GetKernelStatus(ctx context.Context) (*KernelStatus, error) {
	reqCtx, cancel := withDefaultTimeout(ctx, defaultAPITimeout)
	defer cancel()

	body, err := c.DoRequest(reqCtx, http.MethodGet, "/configs", nil)
	if err != nil {
		return nil, err
	}

	var status KernelStatus
	if err := json.Unmarshal(body, &status); err != nil {
		return nil, fmt.Errorf("json unmarshal: %w", err)
	}
	return &status, nil
}

func (c *APIClient) DoRequest(ctx context.Context, method, path string, payload any) ([]byte, error) {
	url := "http://localhost/" + strings.TrimPrefix(path, "/")

	var bodyReader io.Reader
	if payload != nil {
		byteData, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("json marshal: %w", err)
		}
		bodyReader = bytes.NewReader(byteData)
	} else if method == http.MethodPut || method == http.MethodPost || method == http.MethodPatch {
		bodyReader = strings.NewReader("{}")
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("new request: %w", err)
	}

	if bodyReader != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ipc request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxAPIResponseSize))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errMsg := parseAPIErrorMessage(body)
		if errMsg == "" {
			errMsg = http.StatusText(resp.StatusCode)
		}
		return nil, &APIError{StatusCode: resp.StatusCode, Message: errMsg}
	}

	if len(body) == 0 {
		return nil, nil
	}
	return body, nil
}

func parseAPIErrorMessage(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}
	var payload struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		if msg := strings.TrimSpace(payload.Message); msg != "" {
			return msg
		}
	}
	return trimmed
}
