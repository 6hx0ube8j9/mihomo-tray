package fsutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

var ErrSizeLimitExceeded = errors.New("文件体积超出限制")

func SaveTempWithLimit(dir, pattern string, r io.Reader, maxBytes int64) (string, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("创建目录失败: %w", err)
	}

	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpPath := tmp.Name()

	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	n, err := io.Copy(tmp, io.LimitReader(r, maxBytes+1))
	if err != nil {
		return "", fmt.Errorf("写入临时文件失败: %w", err)
	}
	if n > maxBytes {
		return "", fmt.Errorf("%w (上限 %s)", ErrSizeLimitExceeded, formatByteSize(maxBytes))
	}

	if err := tmp.Sync(); err != nil {
		return "", fmt.Errorf("文件刷盘失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("关闭临时文件失败: %w", err)
	}

	cleanup = false
	return tmpPath, nil
}

func CopyFileWithLimit(srcPath, dstPath string, maxBytes int64) error {
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("打开源文件失败: %w", err)
	}
	defer srcFile.Close()

	fi, err := srcFile.Stat()
	if err != nil {
		return fmt.Errorf("读取源文件失败: %w", err)
	}
	if fi.IsDir() {
		return errors.New("源路径不是文件")
	}
	if fi.Size() == 0 {
		return errors.New("源文件内容为空")
	}
	if fi.Size() > maxBytes {
		return fmt.Errorf("%w (上限 %s)", ErrSizeLimitExceeded, formatByteSize(maxBytes))
	}

	tmpPath, err := SaveTempWithLimit(filepath.Dir(dstPath), ".copy_*.tmp", srcFile, maxBytes)
	if err != nil {
		return err
	}

	if err := ReplaceAtomic(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func formatByteSize(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
	)
	switch {
	case n >= mb && n%mb == 0:
		return fmt.Sprintf("%d MB", n/mb)
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/mb)
	case n >= kb && n%kb == 0:
		return fmt.Sprintf("%d KB", n/kb)
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
