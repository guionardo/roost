package main

import (
	"fmt"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

func getIdleTime() (time.Duration, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return 0, fmt.Errorf("failed to connect to system bus: %w", err)
	}
	defer conn.Close()

	var sessionPath dbus.ObjectPath
	loginObj := conn.Object("org.freedesktop.login1", "/org/freedesktop/login1")
	err = loginObj.Call("org.freedesktop.login1.Manager.GetSessionByPID", 0, uint32(os.Getpid())).Store(&sessionPath)
	if err != nil {
		sessionPath = "/org/freedesktop/login1/session/auto"
	}

	sessionObj := conn.Object("org.freedesktop.login1", sessionPath)

	idleHintVar, err := sessionObj.GetProperty("org.freedesktop.login1.Session.IdleHint")
	if err != nil {
		return 0, fmt.Errorf("failed to get IdleHint: %w", err)
	}
	if !idleHintVar.Value().(bool) {
		return 0, nil
	}

	idleSinceVar, err := sessionObj.GetProperty("org.freedesktop.login1.Session.IdleSinceHintMonotonic")
	if err != nil {
		return 0, fmt.Errorf("failed to get IdleSinceHintMonotonic: %w", err)
	}
	idleSinceMicros := idleSinceVar.Value().(uint64)
	if idleSinceMicros == 0 {
		return 0, nil
	}

	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return 0, fmt.Errorf("clock_gettime failed: %w", err)
	}

	nowMicros := uint64(ts.Sec)*1_000_000 + uint64(ts.Nsec)/1_000
	if nowMicros < idleSinceMicros {
		return 0, nil
	}

	return time.Duration(nowMicros-idleSinceMicros) * time.Microsecond, nil
}

func main() {
	idle, err := getIdleTime()
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}
	fmt.Printf("User idle for: %v\n", idle)
}
