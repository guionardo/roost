//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	idleStateDirMu sync.RWMutex
	idleStateDir   string
)

func setIdleStateDir(dir string) {
	idleStateDirMu.Lock()
	idleStateDir = dir
	idleStateDirMu.Unlock()
}

func getIdleStateDir() string {
	idleStateDirMu.RLock()
	defer idleStateDirMu.RUnlock()
	return idleStateDir
}

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	kernel32             = windows.NewLazySystemDLL("kernel32.dll")
	procGetLastInputInfo = user32.NewProc("GetLastInputInfo")
	procGetTickCount64   = kernel32.NewProc("GetTickCount64")
	procGetConsoleWindow = kernel32.NewProc("GetConsoleWindow")
	procShowWindow       = user32.NewProc("ShowWindow")
)

func hideConsoleWindow() {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd != 0 {
		const swHide = 0
		_, _, _ = procShowWindow.Call(hwnd, swHide)
	}
}

type lastInputInfo struct {
	cbSize uint32
	dwTime uint32
}

func getLastInputInfo() (time.Duration, error) {
	var lii lastInputInfo
	lii.cbSize = uint32(unsafe.Sizeof(lii))
	ret, _, callErr := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&lii)))
	if ret == 0 {
		return 0, fmt.Errorf("GetLastInputInfo: %w", callErr)
	}
	// LASTINPUTINFO.dwTime is a 32-bit millisecond tick count; unsigned
	// subtraction handles the ~49.7-day wrap.
	ticks, _, _ := procGetTickCount64.Call()
	idleMillis := uint32(ticks) - lii.dwTime
	return time.Duration(idleMillis) * time.Millisecond, nil
}

func platformIdle(ctx context.Context) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sessionID := windows.WTSGetActiveConsoleSessionId()
	if sessionID == 0xFFFFFFFF {
		return 0, errors.New("no active console session")
	}
	dir := getIdleStateDir()
	if dir == "" {
		return 0, errors.New("idle state directory is not configured")
	}
	data, err := os.ReadFile(idleHelperStatePath(dir, sessionID))
	if err != nil {
		return 0, fmt.Errorf("idle helper state unavailable: %w", err)
	}
	return parseIdleHelperState(data, time.Now())
}

// RunIdleHelper runs in the logged-in user's interactive session, where
// GetLastInputInfo reports that session's input. It writes a small fresh state
// file for the main agent (session 0 cannot read local console input idle).
func RunIdleHelper(ctx context.Context, dir string) error {
	if dir == "" {
		return errors.New("idle helper requires a state directory")
	}
	hideConsoleWindow()
	var sessionID uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &sessionID); err != nil {
		return fmt.Errorf("resolve session id: %w", err)
	}

	write := func() error {
		idle, err := getLastInputInfo()
		if err != nil {
			return err
		}
		foreground, _ := windowsForegroundProcess()
		return writeIdleHelperState(dir, idleHelperState{
			Version:         idleHelperStateVersion,
			SessionID:       sessionID,
			WrittenUnixNano: time.Now().UnixNano(),
			IdleMillis:      idle.Milliseconds(),
			Foreground:      foreground,
			PID:             os.Getpid(),
		})
	}
	if err := write(); err != nil {
		return err
	}

	ticker := time.NewTicker(idleHelperInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := write(); err != nil {
				return err
			}
		}
	}
}
