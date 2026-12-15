//go:build !linux && !darwin && !windows

package agent

import (
	"context"
	"errors"
	"time"
)

func platformIdle(context.Context) (time.Duration, error) {
	return 0, errors.New("idle detection unsupported on this OS")
}
