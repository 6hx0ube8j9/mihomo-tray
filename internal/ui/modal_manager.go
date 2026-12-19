package ui

import (
	"sync"

	"mihomo-tray/internal/sys"
)

type modalManager struct {
	mu     sync.Mutex
	active map[string]uintptr
}

func newModalManager() *modalManager {
	return &modalManager{
		active: make(map[string]uintptr),
	}
}

func (m *modalManager) tryAcquire(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	if hwnd, exists := m.active[key]; exists {
		if hwnd != 0 {
			sys.ActivateWindow(hwnd)
		}
		return false
	}

	m.active[key] = 0
	return true
}

func (m *modalManager) registerHWND(key string, hwnd uintptr) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.active[key]; exists {
		m.active[key] = hwnd
	}
}

func (m *modalManager) release(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.active, key)
}