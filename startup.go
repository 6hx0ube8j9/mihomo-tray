package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"mihomo-tray/internal/config"
	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/logger"
	"mihomo-tray/internal/sys"
)

func superviseStartup(exePath, baseDir string) (*sys.SingleInstanceGuard, io.Closer, *config.Manager) {
	isAutostart := parseIsAutostart(os.Args[1:])
	restartingPID := parseRestartingPID(os.Args[1:])

	guard, isOwner := sys.TryAcquireSingleInstance(domain.AppMutexName, domain.ShowUIEventName, restartingPID)
	if !isOwner {
		sys.NotifyExistingInstance(domain.ShowUIEventName)
		os.Exit(0)
	}

	logWriter := logger.Init(baseDir, restartingPID > 0)

	admin := sys.IsAdmin()
	cfgMgr := config.NewManager(baseDir, exePath)
	cfgMgr.LoadAndInitMemory()
	logger.SyncLogLevel(cfgMgr.GetConfig().General.AppLogLevel)

	slog.Info("程序启动", "admin", admin, "pid", os.Getpid())

	exitProcess := func(code int) {
		if logWriter != nil {
			_ = logWriter.Close()
		}
		if guard != nil {
			guard.Close()
		}
		os.Exit(code)
	}

	var dirErr error
	if !admin {
		dirErr = sys.ValidateDirWritable(baseDir)
	}

	canWrite := admin || (dirErr == nil)
	taskInSync, needElevate := inspectAndSyncAutostart(cfgMgr, exePath, baseDir, admin, canWrite)
	handleElevation(cfgMgr, exePath, baseDir, admin, isAutostart, taskInSync, needElevate, dirErr, &guard, exitProcess)

	return guard, logWriter, cfgMgr
}

func buildSelfElevationArgs() []string {
	var cleanArgs []string
	for _, arg := range os.Args[1:] {
		argClean := strings.ToLower(strings.TrimLeft(arg, "-"))
		if argClean == "restarting" || strings.HasPrefix(argClean, "restarting=") || argClean == "autostart" {
			continue
		}
		cleanArgs = append(cleanArgs, arg)
	}

	cleanArgs = append(cleanArgs, fmt.Sprintf("--restarting=%d", os.Getpid()))
	return cleanArgs
}

func parseIsAutostart(args []string) bool {
	for _, arg := range args {
		if strings.EqualFold(strings.TrimLeft(arg, "-"), "autostart") {
			return true
		}
	}
	return false
}

func parseRestartingPID(args []string) uint32 {
	for _, arg := range args {
		argClean := strings.ToLower(strings.TrimLeft(arg, "-"))
		if strings.HasPrefix(argClean, "restarting=") {
			pidStr := strings.TrimPrefix(argClean, "restarting=")
			if pid, err := strconv.ParseUint(pidStr, 10, 32); err == nil {
				return uint32(pid)
			}
		} else if argClean == "restarting" {
			return 1
		}
	}
	return 0
}

func fileExists(path string) bool {
	clean := strings.Trim(strings.TrimSpace(path), `"`)
	if clean == "" {
		return false
	}
	info, err := os.Stat(clean)
	return err == nil && !info.IsDir()
}

func inspectAndSyncAutostart(cfgMgr *config.Manager, exePath, baseDir string, isAdmin, canWrite bool) (taskInSync, needElevate bool) {
	oldPath, osTaskExists := sys.QueryAutoStartTask(domain.AppTaskName)
	cfgAutostart := cfgMgr.GetConfig().General.Autostart

	if !osTaskExists {
		if !cfgAutostart {
			return false, false
		}
		if !isAdmin {
			return false, true
		}
		if err := sys.ToggleAutoStart(domain.AppTaskName, exePath, baseDir, true); err != nil {
			slog.Error("注册开机自启任务失败", "err", err)
			return false, false
		}
		slog.Info("已注册开机自启任务")
		return true, false
	}

	cleanExe := filepath.Clean(strings.Trim(exePath, `"`))
	samePath := oldPath != "" && strings.EqualFold(oldPath, cleanExe)

	if samePath {
		if cfgAutostart {
			return true, false
		}
		if !isAdmin {
			if canWrite {
				slog.Info("已同步开机自启状态", "enabled", true)
				cfgMgr.Update(func(c *domain.TrayConfig) {
					c.General.Autostart = true
				})
			}
			return true, false
		}

		if err := sys.ToggleAutoStart(domain.AppTaskName, exePath, baseDir, false); err != nil {
			slog.Error("删除开机自启任务失败", "err", err)
			return true, false
		}
		slog.Info("已删除开机自启任务")
		return false, false
	}

	if !cfgAutostart {
		return false, false
	}

	if isAdmin {
		if err := sys.ToggleAutoStart(domain.AppTaskName, exePath, baseDir, true); err != nil {
			slog.Error("更新开机自启任务失败", "path", exePath, "err", err)
			return false, false
		}
		slog.Info("已更新开机自启任务", "path", exePath)
		return true, false
	}

	if !fileExists(oldPath) {
		return false, true
	}

	if canWrite {
		slog.Warn("开机自启任务指向其他路径，已关闭当前自启", "path", oldPath)
		cfgMgr.Update(func(c *domain.TrayConfig) {
			c.General.Autostart = false
		})
	}
	return false, false
}

func handleElevation(
	cfgMgr *config.Manager,
	exePath, baseDir string,
	isAdmin, isAutostart, taskInSync, needElevate bool,
	dirErr error,
	guardPtr **sys.SingleInstanceGuard,
	exitProcess func(int),
) {
	if isAdmin {
		return
	}

	isDirRestricted := dirErr != nil
	if isAutostart && !isDirRestricted {
		return
	}

	cfg := cfgMgr.GetConfig()
	cfgAutostart := cfg.General.Autostart
	runAsAdmin := cfg.General.RunAsAdmin

	if taskInSync && (cfgAutostart || runAsAdmin || isDirRestricted) {
		slog.Debug("尝试静默提权")

		(*guardPtr).Close()
		if err := sys.RunScheduledTask(domain.AppTaskName); err == nil {
			exitProcess(0)
			return
		} else {
			slog.Warn("静默提权失败，回退 UAC", "err", err)
		}

		reacquiredGuard, isOwner := sys.TryAcquireSingleInstance(domain.AppMutexName, domain.ShowUIEventName, 0)
		if !isOwner {
			slog.Info("实例已被接管，退出当前进程")
			exitProcess(0)
			return
		}
		*guardPtr = reacquiredGuard
	}

	if !needElevate && !runAsAdmin && !isDirRestricted {
		return
	}

	if isDirRestricted {
		slog.Warn("程序目录不可写，请求管理员权限", "path", baseDir, "err", dirErr)
	} else {
		slog.Info("请求管理员权限")
	}

	err := sys.RunAsAdmin(exePath, baseDir, buildSelfElevationArgs()...)
	if err == nil {
		exitProcess(0)
		return
	}

	if sys.IsUserCancelled(err) {
		if runAsAdmin || isDirRestricted {
			slog.Info("用户取消授权，程序退出")
			exitProcess(0)
			return
		}

		slog.Info("用户取消授权，已关闭开机自启并继续运行")
		cfgMgr.Update(func(c *domain.TrayConfig) {
			c.General.Autostart = false
		})
		return
	}

	slog.Error("请求管理员权限失败", "err", err)
	if runAsAdmin || isDirRestricted {
		exitProcess(1)
		return
	}
}

func setupSignalHandler(ctx context.Context, cancel context.CancelFunc) {
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(sigCh)
		select {
		case sig := <-sigCh:
			slog.Info("收到终止信号", "sig", sig)
			cancel()
		case <-ctx.Done():
		}
	}()
}

func setupWakeEventListener(ctx context.Context, guard *sys.SingleInstanceGuard, cmdCh chan<- domain.UICommand) {
	if guard == nil {
		return
	}

	guard.ListenWakeEvent(ctx, func() {
		select {
		case cmdCh <- domain.UICommand{
			Action: domain.ActionOpenWebUI,
			OnDone: func() {
				guard.AckWake()
			},
		}:
		default:
			slog.Warn("唤醒指令队列已满，已忽略")
			guard.AckWake()
		}
	})
}
