//go:build windows

package sys

import (
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	hrFileNotFound = 0x80070002
	hrPathNotFound = 0x80070003

	taskCreateOrUpdate        = 6
	taskLogonInteractiveToken = 3
)

var (
	clsidTaskScheduler = windows.GUID{
		Data1: 0x0F87369F,
		Data2: 0xA4E5,
		Data3: 0x4CFC,
		Data4: [8]byte{0xBD, 0x3E, 0x73, 0xE6, 0x15, 0x45, 0x72, 0xDD},
	}
	iidITaskService = windows.GUID{
		Data1: 0x2FABA4C7,
		Data2: 0x4DA9,
		Data3: 0x4013,
		Data4: [8]byte{0x96, 0x97, 0x20, 0xCC, 0x3F, 0xD4, 0x0F, 0x85},
	}
)

func ToggleAutoStart(appName, exePath, baseDir string, enable bool) error {
	if key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE); err == nil {
		_ = key.DeleteValue(appName)
		_ = key.Close()
	}

	taskName := normalizeTaskName(appName)

	if enable {
		absExe, err := filepath.Abs(exePath)
		if err != nil {
			absExe = filepath.Clean(exePath)
		}
		absBase, err := filepath.Abs(baseDir)
		if err != nil {
			absBase = filepath.Clean(baseDir)
		}

		xmlContent := generateTaskXML(absExe, "--autostart", absBase)
		return withTaskFolder(func(folder *comObject) error {
			res, err := folder.callMethod(
				"RegisterTask",
				taskName,
				xmlContent,
				int32(taskCreateOrUpdate),
				nil,
				nil,
				int32(taskLogonInteractiveToken),
				nil,
			)
			res.clear()
			if err != nil {
				return fmt.Errorf("导入开机自启任务失败: %w", err)
			}
			return nil
		})
	}

	return withTaskFolder(func(folder *comObject) error {
		res, err := folder.callMethod("DeleteTask", taskName, int32(0))
		res.clear()
		if err != nil {
			if isTaskNotFoundError(err) {
				return nil
			}
			return fmt.Errorf("删除开机自启任务失败: %w", err)
		}
		return nil
	})
}

func CheckAutoStartStatus(appName string) bool {
	var exists bool
	_ = withTaskFolder(func(folder *comObject) error {
		res, err := folder.callMethod("GetTask", normalizeTaskName(appName))
		res.clear()
		exists = err == nil
		return nil
	})
	return exists
}

func QueryAutoStartTask(appName string) (exePath string, exists bool) {
	_ = withTaskFolder(func(folder *comObject) error {
		taskRes, err := folder.callMethod("GetTask", normalizeTaskName(appName))
		if err != nil {
			return err
		}
		defer taskRes.clear()

		task := taskRes.dispatch()
		if task == nil {
			return nil
		}
		exists = true

		xmlRes, err := task.getProperty("Xml")
		if err != nil {
			return err
		}
		defer xmlRes.clear()

		exePath = parseTaskCommand(xmlRes.bstr())
		return nil
	})
	return exePath, exists
}

func RunScheduledTask(taskName string) error {
	return withTaskFolder(func(folder *comObject) error {
		taskRes, err := folder.callMethod("GetTask", normalizeTaskName(taskName))
		if err != nil {
			return fmt.Errorf("查找计划任务失败: %w", err)
		}
		defer taskRes.clear()

		task := taskRes.dispatch()
		if task == nil {
			return errors.New("计划任务对象无效")
		}

		runRes, err := task.callMethod("Run", nil)
		runRes.clear()
		if err != nil {
			return fmt.Errorf("启动计划任务失败: %w", err)
		}
		return nil
	})
}

func withTaskFolder(fn func(folder *comObject) error) error {
	return withCOM(coinitMultithreaded, func() error {
		service, err := createCOMObject(&clsidTaskScheduler, &iidITaskService)
		if err != nil {
			return fmt.Errorf("create task service: %w", err)
		}
		defer service.release()

		connRes, err := service.callMethod("Connect", nil, nil, nil, nil)
		connRes.clear()
		if err != nil {
			return fmt.Errorf("connect task service: %w", err)
		}

		folderRes, err := service.callMethod("GetFolder", `\`)
		if err != nil {
			return fmt.Errorf("get root task folder: %w", err)
		}
		defer folderRes.clear()

		folder := folderRes.dispatch()
		if folder == nil {
			return errors.New("root task folder is nil")
		}

		return fn(folder)
	})
}

func isTaskNotFoundError(err error) bool {
	var ce *comError
	if !errors.As(err, &ce) {
		return false
	}
	return ce.hr == hrFileNotFound || ce.hr == hrPathNotFound
}

func normalizeTaskName(name string) string {
	return strings.TrimLeft(strings.TrimSpace(name), `\`)
}

func formatTaskCommand(exePath string) string {
	if strings.Contains(exePath, " ") {
		return `"` + exePath + `"`
	}
	return exePath
}

func generateTaskXML(exePath, args, baseDir string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <Delay>PT6S</Delay>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>HighestAvailable</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>Parallel</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>4</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s</Arguments>
      <WorkingDirectory>%s</WorkingDirectory>
    </Exec>
  </Actions>
</Task>`, escapeXML(formatTaskCommand(exePath)), escapeXML(args), escapeXML(baseDir))
}

func escapeXML(s string) string {
	var buf strings.Builder
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func parseTaskCommand(taskXML string) string {
	const (
		startTag = "<Command>"
		endTag   = "</Command>"
	)
	startIdx := strings.Index(taskXML, startTag)
	if startIdx == -1 {
		return ""
	}
	rest := taskXML[startIdx+len(startTag):]
	endIdx := strings.Index(rest, endTag)
	if endIdx == -1 {
		return ""
	}

	raw := strings.TrimSpace(rest[:endIdx])
	path := strings.Trim(html.UnescapeString(raw), `"`)
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}
