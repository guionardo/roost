package agent

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitIdleIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		idleMu.Lock()
		running := idleInFlight
		idleMu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("idle provider goroutine did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCollectIdleSeconds(t *testing.T) {
	oldGet, oldTimeout := getIdle, idleTimeout
	t.Cleanup(func() { getIdle, idleTimeout = oldGet, oldTimeout })
	idleTimeout = time.Second

	getIdle = func(context.Context) (time.Duration, error) { return 125 * time.Second, nil }
	if got := collectIdleSeconds(context.Background()); got != 125 {
		t.Fatalf("got %v, want 125", got)
	}

	getIdle = func(context.Context) (time.Duration, error) { return 0, errors.New("unsupported") }
	if got := collectIdleSeconds(context.Background()); got != -1 {
		t.Fatalf("error got %v, want -1", got)
	}

	getIdle = func(context.Context) (time.Duration, error) { return -3 * time.Second, nil }
	if got := collectIdleSeconds(context.Background()); got != -1 {
		t.Fatalf("negative got %v, want -1", got)
	}
}

func TestCollectIdleSecondsTimeout(t *testing.T) {
	oldGet, oldTimeout := getIdle, idleTimeout
	t.Cleanup(func() { getIdle, idleTimeout = oldGet, oldTimeout })
	idleTimeout = 20 * time.Millisecond
	getIdle = func(ctx context.Context) (time.Duration, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}

	start := time.Now()
	if got := collectIdleSeconds(context.Background()); got != -1 {
		t.Fatalf("timeout got %v, want -1", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
	waitIdleIdle(t)
}

func TestCollectIdleSecondsNonCooperativeProvider(t *testing.T) {
	oldGet, oldTimeout := getIdle, idleTimeout
	t.Cleanup(func() { getIdle, idleTimeout = oldGet, oldTimeout })
	idleTimeout = 20 * time.Millisecond

	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	var calls atomic.Int32
	getIdle = func(context.Context) (time.Duration, error) {
		calls.Add(1)
		<-release
		return 5 * time.Second, nil
	}

	done := make(chan float64, 1)
	go func() { done <- collectIdleSeconds(context.Background()) }()
	select {
	case got := <-done:
		if got != -1 {
			t.Fatalf("timeout got %v, want -1", got)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("collectIdleSeconds blocked on non-cooperative provider")
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1", calls.Load())
	}

	start := time.Now()
	if got := collectIdleSeconds(context.Background()); got != -1 {
		t.Fatalf("in-flight call got %v, want -1", got)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("in-flight call took %v", elapsed)
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1 while previous call is in flight", calls.Load())
	}

	unblock()
	waitIdleIdle(t)
}

func TestLastIdleError(t *testing.T) {
	oldGet, oldTimeout := getIdle, idleTimeout
	t.Cleanup(func() { getIdle, idleTimeout = oldGet, oldTimeout })
	idleTimeout = time.Second

	getIdle = func(context.Context) (time.Duration, error) { return 0, errors.New("helper missing") }
	if got := collectIdleSeconds(context.Background()); got != -1 {
		t.Fatalf("got %v, want -1", got)
	}
	if err := lastIdleError(); err != "helper missing" {
		t.Fatalf("last idle error = %q", err)
	}

	getIdle = func(context.Context) (time.Duration, error) { return 10 * time.Second, nil }
	if got := collectIdleSeconds(context.Background()); got != 10 {
		t.Fatalf("got %v, want 10", got)
	}
	if err := lastIdleError(); err != "" {
		t.Fatalf("last idle error after success = %q", err)
	}
}
