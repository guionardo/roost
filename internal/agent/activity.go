package agent

import (
	"context"
	"sync"
	"time"
)

var idleTimeout = 2 * time.Second

var getIdle = platformIdle

var (
	idleMu       sync.Mutex
	idleInFlight bool
)

func collectIdleSeconds(ctx context.Context) float64 {
	ctx, cancel := context.WithTimeout(ctx, idleTimeout)
	defer cancel()

	idleMu.Lock()
	if idleInFlight {
		idleMu.Unlock()
		return -1
	}
	idleInFlight = true
	idleMu.Unlock()

	type result struct {
		seconds float64
		ok      bool
	}
	done := make(chan result, 1)
	go func() {
		d, err := getIdle(ctx)
		idleMu.Lock()
		idleInFlight = false
		idleMu.Unlock()
		done <- result{seconds: d.Seconds(), ok: err == nil && d >= 0}
	}()

	select {
	case r := <-done:
		if !r.ok {
			return -1
		}
		return r.seconds
	case <-ctx.Done():
		return -1
	}
}
