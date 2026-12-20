package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitForegroundIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		foregroundMu.Lock()
		running := foregroundInFlight
		foregroundMu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("foreground provider goroutine did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestNormalizeForegroundName(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"  Ghostty  ", "Ghostty"},
		{"Google\tChrome", "Google Chrome"},
		{"bad\x00name\n", "bad name"},
		{"", ""},
		{strings.Repeat("a", maxForegroundNameRunes+10), strings.Repeat("a", maxForegroundNameRunes)},
	}
	for _, tc := range cases {
		if got := normalizeForegroundName(tc.in); got != tc.want {
			t.Errorf("normalizeForegroundName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCollectForeground(t *testing.T) {
	oldGet, oldTimeout := getForeground, foregroundTimeout
	t.Cleanup(func() { getForeground, foregroundTimeout = oldGet, oldTimeout })
	foregroundTimeout = time.Second

	getForeground = func(context.Context) (string, error) { return "  Terminal \t ", nil }
	if got := collectForeground(context.Background()); got != "Terminal" {
		t.Fatalf("foreground = %q, want Terminal", got)
	}

	getForeground = func(context.Context) (string, error) { return "", errors.New("unsupported") }
	if got := collectForeground(context.Background()); got != "" {
		t.Fatalf("error foreground = %q, want empty", got)
	}
}

func TestCollectForegroundTimeout(t *testing.T) {
	oldGet, oldTimeout := getForeground, foregroundTimeout
	t.Cleanup(func() { getForeground, foregroundTimeout = oldGet, oldTimeout })
	foregroundTimeout = 20 * time.Millisecond
	getForeground = func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	start := time.Now()
	if got := collectForeground(context.Background()); got != "" {
		t.Fatalf("timeout foreground = %q, want empty", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
	waitForegroundIdle(t)
}

func TestCollectForegroundNonCooperativeProvider(t *testing.T) {
	oldGet, oldTimeout := getForeground, foregroundTimeout
	t.Cleanup(func() { getForeground, foregroundTimeout = oldGet, oldTimeout })
	foregroundTimeout = 20 * time.Millisecond

	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	var calls atomic.Int32
	getForeground = func(context.Context) (string, error) {
		calls.Add(1)
		<-release
		return "Blocked", nil
	}

	done := make(chan string, 1)
	go func() { done <- collectForeground(context.Background()) }()
	select {
	case got := <-done:
		if got != "" {
			t.Fatalf("timeout got %q, want empty", got)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("collectForeground blocked on non-cooperative provider")
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1", calls.Load())
	}
	if got := collectForeground(context.Background()); got != "" {
		t.Fatalf("in-flight call got %q, want empty", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1 while in flight", calls.Load())
	}
	unblock()
	waitForegroundIdle(t)
}
