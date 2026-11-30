package core

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"mihomo-tray/internal/sys"
)

const (
	pipeWaitDelay       = 2 * time.Second
	gracefulStopTimeout = 1500 * time.Millisecond
	killWaitExitBudget  = 3 * time.Second
)

var closedDoneCh = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

type procSession struct {
	cmd     *exec.Cmd
	job     *sys.Job
	pid     uint32
	done    chan struct{}
	waitErr error
}

type ProcessRunner struct {
	exePath string

	active       *procSession
	isKilledByUs atomic.Bool

	mu     sync.Mutex
	killMu sync.Mutex
}

func NewProcessRunner(exePath string) *ProcessRunner {
	if exePath == "" {
		return &ProcessRunner{}
	}
	if absPath, err := filepath.Abs(exePath); err == nil {
		exePath = absPath
	}
	return &ProcessRunner{
		exePath: filepath.Clean(exePath),
	}
}

func terminateProcess(cmd *exec.Cmd, job *sys.Job) {
	if job != nil {
		_ = job.Terminate(0)
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func (r *ProcessRunner) Close() {
	r.Kill()
}

func (r *ProcessRunner) CleanupOrphans() {
	if r.exePath == "" {
		return
	}
	sys.KillOtherProcessesByPath(r.exePath, 0)
}

func (r *ProcessRunner) Start(workDir, targetExe string, args []string, out io.Writer) error {
	cmd := exec.Command(targetExe, args...)
	cmd.Dir = workDir
	cmd.SysProcAttr = sys.BackgroundProcAttr()
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.WaitDelay = pipeWaitDelay

	job, err := sys.NewKillOnCloseJob()
	if err != nil {
		slog.Warn("创建进程保护作业失败", "err", err)
	}

	if err := cmd.Start(); err != nil {
		if job != nil {
			_ = job.Close()
		}
		return err
	}

	if job != nil {
		job.Assign(cmd.Process.Pid)
	}

	sess := &procSession{
		cmd:  cmd,
		job:  job,
		pid:  uint32(cmd.Process.Pid),
		done: make(chan struct{}),
	}

	r.mu.Lock()
	r.isKilledByUs.Store(false)
	r.active = sess
	r.mu.Unlock()

	go func() {
		waitErr := cmd.Wait()
		sess.waitErr = waitErr

		if job != nil {
			_ = job.Terminate(0)
			_ = job.Close()
		} else if errors.Is(waitErr, exec.ErrWaitDelay) {
			r.CleanupOrphans()
		}

		close(sess.done)
	}()

	return nil
}

func (r *ProcessRunner) Wait(ctx context.Context) error {
	r.mu.Lock()
	sess := r.active
	r.mu.Unlock()

	if sess == nil {
		return nil
	}

	select {
	case <-sess.done:
	case <-ctx.Done():
		r.Kill()
		select {
		case <-sess.done:
		default:
			return ctx.Err()
		}
	}

	r.mu.Lock()
	if r.active == sess {
		r.active = nil
	}
	r.mu.Unlock()

	err := sess.waitErr
	if errors.Is(err, exec.ErrWaitDelay) && sess.cmd.ProcessState != nil && sess.cmd.ProcessState.ExitCode() == 0 {
		slog.Info("内核已退出，准备重新接管")
		return nil
	}
	return err
}

func (r *ProcessRunner) Kill() {
	r.killMu.Lock()
	defer r.killMu.Unlock()

	r.mu.Lock()
	sess := r.active
	r.mu.Unlock()

	if sess == nil {
		return
	}

	select {
	case <-sess.done:
		return
	default:
	}

	r.isKilledByUs.Store(true)

	if err := sys.SendCtrlBreak(sess.pid); err == nil {
		graceTimer := time.NewTimer(gracefulStopTimeout)
		select {
		case <-sess.done:
			graceTimer.Stop()
			return
		case <-graceTimer.C:
		}
	}

	terminateProcess(sess.cmd, sess.job)

	exitTimer := time.NewTimer(killWaitExitBudget)
	defer exitTimer.Stop()
	select {
	case <-sess.done:
	case <-exitTimer.C:
	}
}

func (r *ProcessRunner) Done() <-chan struct{} {
	r.mu.Lock()
	sess := r.active
	r.mu.Unlock()
	if sess == nil {
		return closedDoneCh
	}
	return sess.done
}

func (r *ProcessRunner) IsRunning() bool {
	select {
	case <-r.Done():
		return false
	default:
		return true
	}
}

func (r *ProcessRunner) IsKilledByUs() bool {
	return r.isKilledByUs.Load()
}
