//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	wtsapi32                = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSQuerySessionInfo = wtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory       = wtsapi32.NewProc("WTSFreeMemory")
)

const (
	wtsCurrentServerHandle = 0
	noActiveConsoleSession = 0xFFFFFFFF
)

func platformIdle(ctx context.Context) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sessionID := windows.WTSGetActiveConsoleSessionId()
	if sessionID == noActiveConsoleSession {
		return 0, errors.New("no active console session")
	}
	var buf uintptr
	var size uint32
	ret, _, callErr := procWTSQuerySessionInfo.Call(
		wtsCurrentServerHandle,
		uintptr(sessionID),
		uintptr(wtsSessionInfoEx),
		uintptr(unsafe.Pointer(&buf)),
		uintptr(unsafe.Pointer(&size)),
	)
	if ret == 0 {
		return 0, fmt.Errorf("WTSQuerySessionInformation: %w", callErr)
	}
	defer procWTSFreeMemory.Call(buf)
	if buf == 0 || size == 0 {
		return 0, errors.New("WTSQuerySessionInformation: empty buffer")
	}
	data := unsafe.Slice((*byte)(unsafe.Pointer(buf)), int(size))
	return parseWTSIdle(data)
}
