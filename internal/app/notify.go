package app

import (
	"context"
	"errors"
	"log/slog"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/core"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/fsutil"
	"mihomo-tray/internal/webui"
)

const (
	defaultErrorMessage = "操作未能完成，详情请查看日志"
	timeoutErrorMessage = "操作超时，请稍后重试"
)

type actionOriginKey struct{}

func withActionOrigin(ctx context.Context, origin domain.ActionOrigin) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, actionOriginKey{}, origin)
}

func actionOriginFrom(ctx context.Context) domain.ActionOrigin {
	if ctx == nil {
		return domain.OriginSystem
	}
	if origin, ok := ctx.Value(actionOriginKey{}).(domain.ActionOrigin); ok {
		return origin
	}
	return domain.OriginSystem
}

var (
	errKernelNotReady  = errors.New("内核尚未就绪")
	errSystemBusy      = errors.New("系统繁忙，请稍后重试")
	errTunDeviceBusy   = errors.New("虚拟网卡已被其他程序占用")
	errNoProxyPort     = errors.New("未检测到有效代理端口")
	errInvalidPort     = errors.New("端口超出合法范围 (0-65535)")
	errProfileURLEmpty = errors.New("订阅链接为空")
)

var userVisibleErrors = []error{
	errKernelNotReady,
	errSystemBusy,
	errTunDeviceBusy,
	errNoProxyPort,
	errInvalidPort,
	errProfileURLEmpty,
	ErrProfileUpdating,
    core.ErrValidationTimeout,
	core.ErrKernelNotFound,
	core.ErrKernelInvalid,
	config.ErrProfileLimitExceeded,
	config.ErrProfileNameConflict,
	config.ErrProfilePathEmpty,
	config.ErrProfileNotFound,
	config.ErrProfileEmpty,
	config.ErrRemoteHTML,
	webui.ErrCacheBusy,
	webui.ErrPanelBusy,
	webui.ErrWebView2Unavailable,
	webui.ErrInvalidBrowserPath,
	webui.ErrBrowserNotFound,
	config.ErrAppConfigInvalid,
}

func shouldSkipErrorLog(err error) bool {
	return errors.Is(err, errKernelNotReady) ||
		errors.Is(err, errSystemBusy) ||
		errors.Is(err, errTunDeviceBusy) ||
		errors.Is(err, errNoProxyPort) ||
		errors.Is(err, errInvalidPort) ||
		errors.Is(err, errProfileURLEmpty) ||
		errors.Is(err, fsutil.ErrSizeLimitExceeded) ||
		errors.Is(err, ErrProfileUpdating) ||
		errors.Is(err, config.ErrProfileLimitExceeded) ||
		errors.Is(err, config.ErrProfileNameConflict) ||
		errors.Is(err, config.ErrProfilePathEmpty) ||
		errors.Is(err, config.ErrRemoteHTML) ||
		errors.Is(err, webui.ErrPanelBusy) ||
		errors.Is(err, webui.ErrWebView2Unavailable) ||
		errors.Is(err, webui.ErrInvalidBrowserPath) ||
		errors.Is(err, webui.ErrBrowserNotFound)
}

func userFacingMessage(err error) string {
	if err == nil {
		return ""
	}

	var cfgErr *core.ConfigError
	if errors.As(err, &cfgErr) {
		return cfgErr.Error()
	}
	var apiErr *core.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Error()
	}
	var httpErr *config.RemoteStatusError
	if errors.As(err, &httpErr) {
		return httpErr.Error()
	}
	if errors.Is(err, fsutil.ErrSizeLimitExceeded) {
		return errProfileTooLarge.Error()
	}

	for _, target := range userVisibleErrors {
		if errors.Is(err, target) {
			return target.Error()
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return timeoutErrorMessage
	}

	return defaultErrorMessage
}

func (a *Application) showNotice(title, message string) {
	if a.ui != nil && !a.State.IsExiting() {
		a.ui.ShowNotification(title, message)
	}
}

func (a *Application) showError(ctx context.Context, title, message string) {
	if a.ui != nil && !a.State.IsExiting() {
		a.ui.ShowError(actionOriginFrom(ctx), title, message)
	}
}

func (a *Application) reportPanic(ctx context.Context, action string, r any) {
	slog.Error("操作异常", "action", action, "panic", r)
	a.showError(ctx, action, "程序发生内部异常，详情请查看日志")
}

func (a *Application) notifyError(ctx context.Context, action string, err error, logAttrs ...any) {
	if err == nil || a.State.IsExiting() || errors.Is(err, context.Canceled) {
		return
	}

	if !shouldSkipErrorLog(err) {
		args := make([]any, 0, len(logAttrs)+4)
		args = append(args, "action", action)
		args = append(args, logAttrs...)
		args = append(args, "err", err)
		slog.Error("操作失败", args...)
	}

	a.showError(ctx, action, userFacingMessage(err))
}
