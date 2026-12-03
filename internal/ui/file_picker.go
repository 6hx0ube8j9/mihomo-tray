package ui

import (
	"log/slog"
	"path/filepath"

	"github.com/tailscale/walk"

	"mihomo-tray/internal/fsutil"
	"mihomo-tray/internal/sys"
)

func ownerWindowHandle(owner walk.Form) uintptr {
	if owner != nil {
		return uintptr(owner.Handle())
	}
	return 0
}

func runOpenFileDialog(opts sys.FileDialogOptions, errMsg string) (string, bool) {
	selected, ok, err := sys.OpenFileDialog(opts)
	if err != nil {
		slog.Warn(errMsg, "err", err)
		return "", false
	}
	if !ok {
		return "", false
	}
	return filepath.Clean(filepath.FromSlash(selected)), true
}

func RunOpenYAMLFileDialog(owner walk.Form) (string, bool) {
	return runOpenFileDialog(sys.FileDialogOptions{
		OwnerHWND: ownerWindowHandle(owner),
		Title:     "导入本地配置",
		Filters: []sys.FileFilter{
			{Name: "YAML 配置文件 (*.yaml;*.yml)", Spec: "*.yaml;*.yml"},
			{Name: "所有文件 (*.*)", Spec: "*.*"},
		},
	}, "打开配置文件选择框失败")
}

func RunOpenBrowserExeDialog(owner walk.Form, currentPath, baseDir string) (string, bool) {
	return runOpenFileDialog(sys.FileDialogOptions{
		OwnerHWND:  ownerWindowHandle(owner),
		Title:      "选择文件",
		InitialDir: fsutil.ResolveNearestDir(currentPath, baseDir),
		Filters: []sys.FileFilter{
			{Name: "可执行文件 (*.exe)", Spec: "*.exe"},
			{Name: "所有文件 (*.*)", Spec: "*.*"},
		},
	}, "打开浏览器选择框失败")
}
