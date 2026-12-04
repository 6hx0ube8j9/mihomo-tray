package core

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/logger"
	"mihomo-tray/internal/sys"
)

const (
	maxCrashWindow      = 30 * time.Minute
	readyTimeout        = 60 * time.Second
	readyPollInterval   = 100 * time.Millisecond
	slowPollInterval    = 2 * time.Second
	quickCrashThreshold = 5 * time.Second
	maxConsecutiveCrash = 3
	defaultRestartDelay = 500 * time.Millisecond
	maxRestartDelay     = 5 * time.Second
)

var ErrKernelExitedEarly = errors.New("内核进程已提前退出")

type KernelEventType int

const (
	EventKernelReady KernelEventType = iota
	EventKernelStopped
	EventKernelCrashed
	EventKernelHalted
)

type KernelEvent struct {
	Type KernelEventType
	Err  error
}

func GetKernelPath(baseDir string) string {
	return filepath.Join(baseDir, domain.KernelExeName)
}

type KernelManager struct {
	baseDir string
	api     *APIClient
	logger  *logger.CoreLogger
	runner  *ProcessRunner

	mu       sync.Mutex
	isPaused bool
	gen      uint64
	wakeCh   chan struct{}
}

func NewKernelManager(baseDir string, api *APIClient) *KernelManager {
	return &KernelManager{
		baseDir: baseDir,
		api:     api,
		logger:  logger.NewCoreLogger(baseDir),
		runner:  NewProcessRunner(GetKernelPath(baseDir)),
		wakeCh:  make(chan struct{}, 1),
	}
}

func (km *KernelManager) RunDaemon(ctx context.Context, eventCh chan<- KernelEvent) {
	backoff := newCrashBackoff()
	km.runner.CleanupOrphans()

	for {
		if ctx.Err() != nil {
			km.runner.Kill()
			return
		}

		if km.waitIfPaused(ctx) {
			backoff.reset()
			continue
		}

		sessionGen := km.currentGen()
		res := km.runSession(ctx, eventCh)
		if res.isAppExiting {
			return
		}

		if km.currentGen() != sessionGen {
			backoff.reset()
			if !emitKernelEvent(ctx, eventCh, KernelEvent{Type: EventKernelStopped}) {
				return
			}
			continue
		}

		var exitEvent KernelEventType
		var haltErr error
		halted := false

		if res.isCrash {
			halted, haltErr = km.handleSessionCrash(res, sessionGen, &backoff)
			if halted {
				exitEvent = EventKernelHalted
			} else {
				exitEvent = EventKernelCrashed
			}
		} else {
			backoff.reset()
			exitEvent = EventKernelStopped
		}

		if !emitKernelEvent(ctx, eventCh, KernelEvent{Type: exitEvent, Err: haltErr}) {
			return
		}

		if halted || km.currentGen() != sessionGen {
			continue
		}

		km.waitBackoff(ctx, backoff.delay)
	}
}

func (km *KernelManager) WaitForReady(ctx context.Context) error {
	if km.api == nil {
		return nil
	}

	procDone := km.runner.Done()
	ticker := time.NewTicker(readyPollInterval)
	defer ticker.Stop()

	startTime := time.Now()
	hasLoggedSlow := false

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-procDone:
			return ErrKernelExitedEarly
		case <-ticker.C:
			reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := km.api.Ping(reqCtx)
			cancel()
			if err == nil {
				return nil
			}

			select {
			case <-procDone:
				return ErrKernelExitedEarly
			default:
			}

			if !hasLoggedSlow && time.Since(startTime) > 10*time.Second {
				ticker.Reset(slowPollInterval)
				slog.Info("内核启动中，请稍等")
				hasLoggedSlow = true
			}
		}
	}
}

func (km *KernelManager) Restart() {
	km.mu.Lock()
	km.gen++
	km.isPaused = false
	km.mu.Unlock()

	km.KillCurrent()
	select {
	case km.wakeCh <- struct{}{}:
	default:
	}
}

func (km *KernelManager) HaltDaemon() {
	km.mu.Lock()
	km.isPaused = true
	select {
	case <-km.wakeCh:
	default:
	}
	km.mu.Unlock()
	km.KillCurrent()
}

func (km *KernelManager) KillCurrent() {
	if km.runner != nil {
		km.runner.Kill()
	}
}

func (km *KernelManager) IsPaused() bool {
	km.mu.Lock()
	defer km.mu.Unlock()
	return km.isPaused
}

func (km *KernelManager) Close() {
	if km.runner != nil {
		km.runner.Close()
	}
	if km.logger != nil {
		_ = km.logger.Close()
	}
}

func (km *KernelManager) runSession(ctx context.Context, eventCh chan<- KernelEvent) sessionResult {
	absBaseDir, _ := filepath.Abs(km.baseDir)
	target := GetKernelPath(absBaseDir)
	runtimeAbs := filepath.Join(absBaseDir, domain.RuntimeConfigName)
	args := []string{"-d", ".", "-f", runtimeAbs}

	errBuf := logger.NewTailBuffer()
	startTime := time.Now()

	if err := km.runner.Start(absBaseDir, target, args, errBuf); err != nil {
		return sessionResult{
			isCrash:      true,
			startErr:     err,
			isAppExiting: ctx.Err() != nil || sys.IsSystemShuttingDown(),
		}
	}
	if km.api != nil {
		defer km.api.CloseIdleConnections()
	}

	readyCtx, cancelReady := context.WithTimeout(ctx, readyTimeout)
	readyErr := km.WaitForReady(readyCtx)
	cancelReady()

	timedOut := false
	switch readyErr {
	case nil:
		if !emitKernelEvent(ctx, eventCh, KernelEvent{Type: EventKernelReady}) {
			km.runner.Kill()
		}
	case context.DeadlineExceeded:
		if !km.runner.IsKilledByUs() && ctx.Err() == nil {
			timedOut = true
			km.runner.Kill()
		}
	}

	waitErr := km.runner.Wait(ctx)
	runDuration := time.Since(startTime)

	isAppExiting := ctx.Err() != nil || sys.IsSystemShuttingDown()
	isCrash := !isAppExiting && (timedOut || ((waitErr != nil || readyErr != nil) && !km.runner.IsKilledByUs()))

	return sessionResult{
		runDuration:  runDuration,
		wasReady:     readyErr == nil,
		isCrash:      isCrash,
		timedOut:     timedOut,
		crashLog:     strings.TrimSpace(errBuf.String()),
		isAppExiting: isAppExiting,
	}
}

func (km *KernelManager) handleSessionCrash(res sessionResult, sessionGen uint64, backoff *crashBackoff) (halted bool, haltErr error) {
	if res.startErr != nil {
		if errors.Is(res.startErr, os.ErrNotExist) {
			slog.Error("内核文件缺失，已暂停", "err", res.startErr)
			backoff.reset()
			if km.haltIfCurrent(sessionGen) {
				return true, res.startErr
			}
			return false, nil
		}

		isFirst := backoff.count == 0
		if backoff.recordCrash(res.runDuration) {
			slog.Error("内核连续启动失败，已暂停", "err", res.startErr)
			backoff.reset()
			if km.haltIfCurrent(sessionGen) {
				return true, res.startErr
			}
			return false, nil
		}
		if isFirst {
			slog.Warn("启动内核失败，准备重试", "err", res.startErr)
		}
		backoff.advanceDelay()
		return false, nil
	}

	summary := analyzeKernelLog(res.crashLog)
	hasCoreLog := km.logger != nil && km.logger.WriteErrors(summary.errorLines)
	errMsg := summary.primaryError()

	logCrash := func(level slog.Level, msg string, extra ...any) {
		args := make([]any, 0, len(extra)+4)
		args = append(args, extra...)
		if errMsg != "" {
			args = append(args, "reason", errMsg)
		}
		if hasCoreLog {
			args = append(args, "log", domain.CoreLogFile)
		}
		slog.Log(context.Background(), level, msg, args...)
	}

	if res.timedOut {
		logCrash(slog.LevelError, "内核启动超时，已暂停")
		backoff.reset()
		if !km.haltIfCurrent(sessionGen) {
			return false, nil
		}
		if errMsg != "" {
			return true, &ConfigError{Msg: errMsg}
		}
		return true, context.DeadlineExceeded
	}

	if summary.hasFatal {
		logCrash(slog.LevelError, "内核致命错误，已暂停")
		backoff.reset()
		if !km.haltIfCurrent(sessionGen) {
			return false, nil
		}
		if errMsg != "" {
			return true, &ConfigError{Msg: errMsg}
		}
		return true, errors.New("内核致命错误")
	}

	if res.wasReady && res.runDuration >= quickCrashThreshold {
		logCrash(slog.LevelError, "内核异常退出，准备重启")
		backoff.reset()
		return false, nil
	}

	if backoff.recordCrash(res.runDuration) {
		logCrash(slog.LevelError, "内核连续异常退出，已暂停")
		backoff.reset()
		if !km.haltIfCurrent(sessionGen) {
			return false, nil
		}
		if errMsg != "" {
			return true, &ConfigError{Msg: errMsg}
		}
		return true, errors.New("内核连续异常退出")
	}

	if backoff.count == 1 {
		logCrash(slog.LevelWarn, "内核异常退出，准备重试", "delay", backoff.delay)
	}
	backoff.advanceDelay()
	return false, nil
}

func (km *KernelManager) currentGen() uint64 {
	km.mu.Lock()
	defer km.mu.Unlock()
	return km.gen
}

func (km *KernelManager) haltIfCurrent(sessionGen uint64) bool {
	km.mu.Lock()
	if km.gen != sessionGen {
		km.mu.Unlock()
		return false
	}
	km.isPaused = true
	select {
	case <-km.wakeCh:
	default:
	}
	km.mu.Unlock()
	return true
}

func (km *KernelManager) waitIfPaused(ctx context.Context) bool {
	km.mu.Lock()
	paused := km.isPaused
	km.mu.Unlock()

	if !paused {
		return false
	}

	select {
	case <-km.wakeCh:
		return true
	case <-ctx.Done():
		return false
	}
}

func (km *KernelManager) waitBackoff(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
	case <-timer.C:
	case <-km.wakeCh:
	}
}

type sessionResult struct {
	runDuration  time.Duration
	wasReady     bool
	isCrash      bool
	timedOut     bool
	startErr     error
	crashLog     string
	isAppExiting bool
}

type crashBackoff struct {
	count      int
	firstCrash time.Time
	delay      time.Duration
}

func newCrashBackoff() crashBackoff {
	return crashBackoff{delay: defaultRestartDelay}
}

func (b *crashBackoff) reset() {
	b.count = 0
	b.firstCrash = time.Time{}
	b.delay = defaultRestartDelay
}

func (b *crashBackoff) recordCrash(runDuration time.Duration) bool {
	if runDuration >= quickCrashThreshold {
		return false
	}

	now := time.Now()
	if b.firstCrash.IsZero() || now.Sub(b.firstCrash) >= maxCrashWindow {
		b.firstCrash = now
		b.count = 1
	} else {
		b.count++
	}
	return b.count >= maxConsecutiveCrash
}

func (b *crashBackoff) advanceDelay() {
	next := b.delay * 2
	if next > maxRestartDelay {
		next = maxRestartDelay
	}
	b.delay = next
}

func emitKernelEvent(ctx context.Context, eventCh chan<- KernelEvent, ev KernelEvent) bool {
	select {
	case <-ctx.Done():
		return false
	case eventCh <- ev:
		return true
	}
}

type kernelLogSummary struct {
	hasFatal     bool
	lastFatalMsg string
	lastErrorMsg string
	errorLines   []string
}

func (s kernelLogSummary) primaryError() string {
	if s.lastFatalMsg != "" {
		return s.lastFatalMsg
	}
	return s.lastErrorMsg
}

func analyzeKernelLog(logText string) kernelLogSummary {
	var summary kernelLogSummary
	var lastWritten string

	for _, line := range strings.Split(logText, "\n") {
		isErr, isFatal, msg := parseKernelLogLine(line)
		if !isErr || msg == "" {
			continue
		}
		if isFatal {
			summary.hasFatal = true
			summary.lastFatalMsg = msg
		}
		summary.lastErrorMsg = msg

		if msg != lastWritten {
			summary.errorLines = append(summary.errorLines, msg)
			lastWritten = msg
		}
	}

	return summary
}

func parseKernelLogLine(raw string) (isError bool, isFatal bool, msg string) {
	line := strings.TrimSpace(raw)
	if line == "" {
		return false, false, ""
	}

	lower := strings.ToLower(line)
	if strings.HasPrefix(lower, "panic:") || strings.HasPrefix(lower, "fatal error:") {
		return true, true, line
	}

	if _, afterLevel, ok := strings.Cut(lower, "level="); ok {
		lvl := afterLevel
		if end := strings.IndexAny(afterLevel, " \t"); end != -1 {
			lvl = afterLevel[:end]
		}
		lvl = strings.Trim(lvl, `"'`)

		switch lvl {
		case "fatal", "panic":
			return true, true, extractLogrusMsg(line)
		case "error":
			return true, false, extractLogrusMsg(line)
		default:
			return false, false, ""
		}
	}

	if strings.HasPrefix(lower, "fata[") || strings.Contains(lower, "[fatal]") {
		if _, after, ok := strings.Cut(line, "]"); ok {
			if trimmed := strings.TrimSpace(after); trimmed != "" {
				return true, true, trimmed
			}
		}
		return true, true, line
	}

	if strings.HasPrefix(lower, "erro[") || strings.HasPrefix(lower, "err[") || strings.Contains(lower, "[error]") {
		if _, after, ok := strings.Cut(line, "]"); ok {
			if trimmed := strings.TrimSpace(after); trimmed != "" {
				return true, false, trimmed
			}
		}
		return true, false, line
	}

	return false, false, ""
}

func extractLogrusMsg(line string) string {
	_, after, ok := strings.Cut(line, "msg=")
	if !ok {
		return line
	}
	after = strings.TrimSpace(after)
	if after == "" {
		return ""
	}
	if !strings.HasPrefix(after, `"`) {
		msg, _, _ := strings.Cut(after, "\n")
		return strings.TrimSpace(strings.TrimRight(msg, "\r"))
	}

	escaped := false
	for i := 1; i < len(after); i++ {
		if escaped {
			escaped = false
			continue
		}
		if after[i] == '\\' {
			escaped = true
			continue
		}
		if after[i] == '"' {
			if unquoted, err := strconv.Unquote(after[:i+1]); err == nil {
				return strings.TrimSpace(unquoted)
			}
			return strings.TrimSpace(strings.ReplaceAll(after[1:i], `\"`, `"`))
		}
	}
	return strings.TrimSpace(strings.Trim(after, `"`))
}