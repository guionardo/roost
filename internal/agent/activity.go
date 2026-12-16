package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var idleTimeout = 2 * time.Second

var getIdle = platformIdle

var (
	idleMu       sync.Mutex
	idleInFlight bool
	idleErrMu    sync.Mutex
	idleLastErr  string
)

func collectIdle(ctx context.Context) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, idleTimeout)
	defer cancel()

	idleMu.Lock()
	if idleInFlight {
		idleMu.Unlock()
		return -1, errors.New("idle check already in progress")
	}
	idleInFlight = true
	idleMu.Unlock()

	type result struct {
		seconds float64
		err     error
	}
	done := make(chan result, 1)
	go func() {
		d, err := getIdle(ctx)
		idleMu.Lock()
		idleInFlight = false
		idleMu.Unlock()
		if err == nil && d < 0 {
			err = fmt.Errorf("idle provider returned negative duration %s", d)
		}
		if err != nil {
			done <- result{err: err}
			return
		}
		done <- result{seconds: d.Seconds()}
	}()

	select {
	case r := <-done:
		return r.seconds, r.err
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

func collectIdleSeconds(ctx context.Context) float64 {
	seconds, err := collectIdle(ctx)
	idleErrMu.Lock()
	if err != nil {
		idleLastErr = err.Error()
	} else {
		idleLastErr = ""
	}
	idleErrMu.Unlock()
	if err != nil {
		return -1
	}
	return seconds
}

func lastIdleError() string {
	idleErrMu.Lock()
	defer idleErrMu.Unlock()
	return idleLastErr
}
