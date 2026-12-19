package logger

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mihomo-tray/internal/domain"
)

const MaxCoreLogSize = 64 * 1024

type CoreLogger struct {
	writer *RollingLogWriter
	mu     sync.Mutex
}

func NewCoreLogger(baseDir string) *CoreLogger {
	logPath := filepath.Join(baseDir, domain.LogsDir, domain.CoreLogFile)
	return &CoreLogger{
		writer: NewRollingWriter(logPath, MaxCoreLogSize),
	}
}

func (l *CoreLogger) WriteErrors(lines []string) bool {
	if l == nil || l.writer == nil || len(lines) == 0 {
		return false
	}

	timestamp := time.Now().Format(domain.TimeFormatLog)
	var buf bytes.Buffer
	written := false

	for _, line := range lines {
		msg := strings.TrimSpace(line)
		if msg == "" {
			continue
		}
		fmt.Fprintf(&buf, "[%s] [ERROR] %s\r\n", timestamp, msg)
		written = true
	}
	if !written {
		return false
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, err := l.writer.Write(buf.Bytes()); err != nil {
		return false
	}
	_ = l.writer.Sync()
	return true
}

func (l *CoreLogger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.writer != nil {
		return l.writer.Close()
	}
	return nil
}
