package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBuildMetricsIncludesIdleSeconds(t *testing.T) {
	oldGet, oldForeground := getIdle, getForeground
	t.Cleanup(func() { getIdle, getForeground = oldGet, oldForeground })

	getIdle = func(context.Context) (time.Duration, error) { return 42 * time.Second, nil }
	getForeground = func(context.Context) (string, error) { return "Terminal", nil }
	m := buildMetrics(context.Background(), []float64{12.5})
	if m.CPU != 12.5 || m.IdleSeconds != 42 || m.Foreground != "Terminal" {
		t.Fatalf("metrics = %+v", m)
	}

	getIdle = func(context.Context) (time.Duration, error) { return 0, errors.New("unsupported") }
	getForeground = func(context.Context) (string, error) { return "", errors.New("unsupported") }
	m = buildMetrics(context.Background(), []float64{1})
	if m.IdleSeconds != -1 || m.Foreground != "" {
		t.Fatalf("unknown activity = %+v, want idle -1 and empty foreground", m)
	}
}
