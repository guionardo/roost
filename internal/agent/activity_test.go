package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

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
}
