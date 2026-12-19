//go:build windows

package sys

import (
	"context"
	"log/slog"
	"net"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

const (
	networkDebounceMs    = 250
	fallbackPollInterval = 2 * time.Second
	sioAddressListChange = 0x28000017
)

func IsTunActive(targetDevice string) bool {
	target := strings.ToLower(strings.TrimSpace(targetDevice))
	if target == "" {
		return false
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		slog.Warn("获取系统网卡列表失败", "err", err)
		return false
	}

	for _, i := range ifaces {
		name := strings.ToLower(i.Name)
		if name == target || strings.HasPrefix(name, target+" ") {
			if i.Flags&net.FlagUp != 0 {
				return true
			}
		}
	}

	return false
}

func WatchNetworkInterfaces(ctx context.Context, eventCh chan<- struct{}) {
	if ctx.Err() != nil {
		return
	}

	if err := watchNetworkInterfacesOverlapped(ctx, eventCh); err != nil && ctx.Err() == nil {
		slog.Warn("网络监听异常，改用定时轮询", "err", err)
		fallbackWatch(ctx, eventCh)
	}
}

func watchNetworkInterfacesOverlapped(ctx context.Context, eventCh chan<- struct{}) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var wsaData windows.WSAData
	if err := windows.WSAStartup(0x0202, &wsaData); err != nil {
		return err
	}
	defer func() { _ = windows.WSACleanup() }()

	// OVERLAPPED.HEvent requires a manual-reset event for GetOverlappedResult safety.
	notifyEvent, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(notifyEvent)

	cancelEvent, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(cancelEvent)

	fd, err := windows.Socket(windows.AF_INET, windows.SOCK_DGRAM, windows.IPPROTO_UDP)
	if err != nil {
		return err
	}

	var overlapped windows.Overlapped
	var bytesReturned uint32
	var pending bool

	defer func() {
		if pending {
			err := windows.CancelIoEx(fd, &overlapped)
			if err == nil || err == windows.ERROR_NOT_FOUND {
				var transferred uint32
				_ = windows.GetOverlappedResult(fd, &overlapped, &transferred, true)
			}
		}
		_ = windows.Closesocket(fd)
		runtime.KeepAlive(&overlapped)
		runtime.KeepAlive(&bytesReturned)
	}()

	afterDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		defer close(afterDone)
		_ = windows.SetEvent(cancelEvent)
	})
	defer func() {
		if !stopCancel() {
			<-afterDone
		}
	}()

	arm := func() error {
		if err := windows.ResetEvent(notifyEvent); err != nil {
			return err
		}
		overlapped = windows.Overlapped{HEvent: notifyEvent}
		err := windows.WSAIoctl(fd, sioAddressListChange, nil, 0, nil, 0, &bytesReturned, &overlapped, 0)
		if err == nil {
			pending = false
			return windows.SetEvent(notifyEvent)
		}
		if err == windows.ERROR_IO_PENDING {
			pending = true
			return nil
		}
		pending = false
		return err
	}

	if err := arm(); err != nil {
		return err
	}

	select {
	case eventCh <- struct{}{}:
	default:
	}

	handles := [2]windows.Handle{cancelEvent, notifyEvent}
	waitTimeout := uint32(windows.INFINITE)
	hasPendingUpdate := false

	for {
		event, err := windows.WaitForMultipleObjects(handles[:], false, waitTimeout)
		if err != nil {
			return err
		}

		switch event {
		case windows.WAIT_OBJECT_0:
			return nil

		case windows.WAIT_OBJECT_0 + 1:
			if pending {
				var transferred uint32
				if err := windows.GetOverlappedResult(fd, &overlapped, &transferred, false); err != nil {
					if err != windows.ERROR_IO_INCOMPLETE {
						pending = false
					}
					return err
				}
				pending = false
			}
			if err := arm(); err != nil {
				return err
			}
			waitTimeout = networkDebounceMs
			hasPendingUpdate = true

		case uint32(windows.WAIT_TIMEOUT):
			waitTimeout = windows.INFINITE
			if hasPendingUpdate {
				hasPendingUpdate = false
				if ctx.Err() != nil {
					return nil
				}
				select {
				case eventCh <- struct{}{}:
				default:
				}
			}
		}
	}
}

func fallbackWatch(ctx context.Context, eventCh chan<- struct{}) {
	select {
	case eventCh <- struct{}{}:
	default:
	}

	ticker := time.NewTicker(fallbackPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			select {
			case eventCh <- struct{}{}:
			default:
			}
		}
	}
}
