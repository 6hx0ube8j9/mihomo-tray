package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"time"

	"mihomo-tray/internal/logger"
	"mihomo-tray/internal/sys"
)

const DefaultValidationTimeout = 15 * time.Second

var ErrValidationTimeout = errors.New("配置校验超时")

func TestConfig(ctx context.Context, exePath, workDir string, yamlBytes []byte, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if timeout <= 0 {
		timeout = DefaultValidationTimeout
	}

	tmpFile, err := os.CreateTemp(workDir, ".check-*.yaml")
	if err != nil {
		return fmt.Errorf("create test config: %w", err)
	}
	yamlAbsPath := tmpFile.Name()
	defer os.Remove(yamlAbsPath)

	if _, err := tmpFile.Write(yamlBytes); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write test config: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close test config: %w", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	outBuf := logger.NewTailBuffer()
	cmd := exec.Command(exePath, "-d", ".", "-t", "-f", yamlAbsPath)
	cmd.Dir = workDir
	cmd.SysProcAttr = sys.BackgroundProcAttr()
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf
	cmd.WaitDelay = pipeWaitDelay

	job, jobErr := sys.NewKillOnCloseJob()
	if jobErr != nil {
		slog.Warn("创建校验进程作业失败", "err", jobErr)
	}

    if err := cmd.Start(); err != nil {
		if job != nil {
			_ = job.Close()
		}
		switch {
		case errors.Is(err, os.ErrNotExist):
			return fmt.Errorf("%w: %w", ErrKernelNotFound, err)
		case sys.IsInvalidExecutableError(err):
			return fmt.Errorf("%w: %w", ErrKernelInvalid, err)
		default:
			return fmt.Errorf("start validator: %w", err)
		}
	}

	if job != nil {
		job.Assign(cmd.Process.Pid)
	}

	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-runCtx.Done():
			terminateProcess(cmd, job)
		case <-stopWatch:
		}
	}()

	waitErr := cmd.Wait()
	close(stopWatch)
	<-watchDone

	if job != nil {
		_ = job.Terminate(0)
		_ = job.Close()
	}

	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return ErrValidationTimeout
	}

	if waitErr != nil {
		summary := analyzeKernelLog(outBuf.String())
		if msg := summary.primaryError(); msg != "" {
			return &ConfigError{Msg: msg}
		}
		return waitErr
	}

	return nil
}
