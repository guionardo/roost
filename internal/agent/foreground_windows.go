//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// platformForeground reads the foreground process name captured by the
// interactive-session RoostAgentIdle helper. The main agent runs in session 0,
// where GetForegroundWindow does not see the interactive console desktop.
func platformForeground(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sessionID := windows.WTSGetActiveConsoleSessionId()
	if sessionID == 0xFFFFFFFF {
		return "", errors.New("no active console session")
	}
	dir := getIdleStateDir()
	if dir == "" {
		return "", errors.New("idle state directory is not configured")
	}
	data, err := os.ReadFile(idleHelperStatePath(dir, sessionID))
	if err != nil {
		return "", fmt.Errorf("idle helper state unavailable: %w", err)
	}
	state, _, err := parseIdleHelperStateFull(data, time.Now())
	if err != nil {
		return "", err
	}
	if state.Foreground == "" {
		return "", errors.New("foreground process unavailable from idle helper")
	}
	return state.Foreground, nil
}

// windowsForegroundProcess must run in the interactive user session (the
// RoostAgentIdle helper). It returns the executable file name only, never the
// window title.
func windowsForegroundProcess() (string, error) {
	hwnd := windows.GetForegroundWindow()
	if hwnd == 0 {
		return "", errors.New("no foreground window")
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err != nil {
		return "", fmt.Errorf("GetWindowThreadProcessId: %w", err)
	}
	if pid == 0 {
		return "", errors.New("foreground window has no process id")
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", fmt.Errorf("OpenProcess: %w", err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &size); err != nil {
		return "", fmt.Errorf("QueryFullProcessImageName: %w", err)
	}
	full := windows.UTF16ToString(buf[:size])
	name := filepath.Base(full)
	if name == "" || name == "." || name == string(filepath.Separator) {
		return "", errors.New("empty foreground process name")
	}
	return name, nil
}
