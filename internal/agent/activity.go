package agent

import (
	"context"
	"time"
)

var idleTimeout = 2 * time.Second

var getIdle = platformIdle

func collectIdleSeconds(ctx context.Context) float64 {
	ctx, cancel := context.WithTimeout(ctx, idleTimeout)
	defer cancel()
	d, err := getIdle(ctx)
	if err != nil || d < 0 {
		return -1
	}
	return d.Seconds()
}
