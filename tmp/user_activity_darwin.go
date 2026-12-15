//go:build darwin

package main

import (
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"time"
)

var hidIdleRegex = regexp.MustCompile(`"HIDIdleTime"\s*=\s*(\d+)`)

func getIdleTime() (time.Duration, error) {
	out, err := exec.Command("ioreg", "-c", "IOHIDSystem", "-d", "4").Output()
	if err != nil {
		return 0, fmt.Errorf("ioreg failed: %w", err)
	}

	match := hidIdleRegex.FindSubmatch(out)
	if len(match) < 2 {
		return 0, fmt.Errorf("HIDIdleTime not found in ioreg output")
	}

	nanos, err := strconv.ParseInt(string(match[1]), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid HIDIdleTime value: %w", err)
	}

	return time.Duration(nanos) * time.Nanosecond, nil
}
