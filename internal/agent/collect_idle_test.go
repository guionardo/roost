package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBuildMetricsIncludesIdleSeconds(t *testing.T) {
	oldGet := getIdle
	t.Cleanup(func() { getIdle = oldGet })

	getIdle = func(context.Context) (time.Duration, error) { return 42 * time.Second, nil }
	m := buildMetrics(context.Background(), []float64{12.5})
	if m.CPU != 12.5 || m.IdleSeconds != 42 {
		t.Fatalf("metrics = %+v", m)
	}

	getIdle = func(context.Context) (time.Duration, error) { return 0, errors.New("unsupported") }
	m = buildMetrics(context.Background(), []float64{1})
	if m.IdleSeconds != -1 {
		t.Fatalf("unknown idle = %v, want -1", m.IdleSeconds)
	}
}
