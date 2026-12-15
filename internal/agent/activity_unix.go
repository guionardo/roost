//go:build linux || darwin

package agent

import (
	"context"
	"time"

	"github.com/lextoumbourou/idle"
)

func platformIdle(ctx context.Context) (time.Duration, error) {
	return idle.GetContext(ctx)
}
