package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func WriteAtomic(targetPath string, content []byte) error {
	targetDir := filepath.Dir(targetPath)
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return fmt.Errorf("创建目录失败: %w", err)
	}

	tmpFile, err := os.CreateTemp(targetDir, ".tmp_*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpName := tmpFile.Name()

	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmpFile.Write(content); err != nil {
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("文件刷盘失败: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("关闭临时文件失败: %w", err)
	}

	if err := ReplaceAtomic(tmpName, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func ReplaceAtomic(sourcePath, targetPath string) error {
	const (
		maxAttempts = 3
		retryDelay  = 20 * time.Millisecond
	)

	var lastErr error
	for i := 0; i < maxAttempts; i++ {
		if i > 0 {
			time.Sleep(retryDelay)
		}
		if err := os.Rename(sourcePath, targetPath); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return fmt.Errorf("替换文件失败: %w", lastErr)
}
