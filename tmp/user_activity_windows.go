package main

import (
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

type lastInputInfo struct {
	cbSize uint32
	dwTime uint32
}

var (
	user32           = syscall.NewLazyDLL("user32.dll")
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	getLastInputInfo = user32.NewProc("GetLastInputInfo")
	getTickCount     = kernel32.NewProc("GetTickCount")
)

func getIdleTime() (time.Duration, error) {
	var lii lastInputInfo
	lii.cbSize = uint32(unsafe.Sizeof(lii))

	ret, _, err := getLastInputInfo.Call(uintptr(unsafe.Pointer(&lii)))
	if ret == 0 {
		return 0, err
	}

	ticks, _, _ := getTickCount.Call()
	idleMillis := uint32(ticks) - lii.dwTime
	return time.Duration(idleMillis) * time.Millisecond, nil
}

func main() {
	idle, _ := getIdleTime()
	fmt.Printf("User idle for: %v\n", idle)
}
