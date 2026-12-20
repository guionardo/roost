package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

func TestParseSmartInterval(t *testing.T) {
	cases := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"30m", 30 * time.Minute, false},
		{"0", 0, false},
		{"bad", 0, true},
		{"-1m", 0, true},
		{"", 0, true},
	}
	for _, tc := range cases {
		got, err := ParseSmartInterval(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("ParseSmartInterval(%q) = %s, %v; want %s, err=%v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestSmartCollectorMissingTool(t *testing.T) {
	c := newSmartCollector("", time.Hour, nil)
	c.lookPath = func(string) (string, error) { return "", errors.New("not found") }
	c.now = func() time.Time { return time.Unix(1234, 0) }

	report := c.Poll(context.Background())
	if report.State != "missing_tool" || report.CheckedAt != 1234 || len(report.Drives) != 0 {
		t.Fatalf("report = %+v", report)
	}
	if report.Remedy == "" || !strings.Contains(report.Message, "smartctl") {
		t.Fatalf("report missing guidance: %+v", report)
	}
	snap := c.Snapshot()
	if snap == nil || snap.State != "missing_tool" {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestSmartCollectorPollDrives(t *testing.T) {
	var calls [][]string
	c := newSmartCollector("smartctl", time.Hour, nil)
	c.goos = "linux"
	c.now = func() time.Time { return time.Unix(1000, 0) }
	c.lookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	c.run = func(_ context.Context, name string, args ...string) ([]byte, []byte, int, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case slices.Contains(args, "--scan"):
			return []byte(smartScanFixture), nil, 0, nil
		case slices.Contains(args, "/dev/sda"):
			return []byte(smartATAFixture), nil, 0, nil
		case slices.Contains(args, "/dev/nvme0"):
			return []byte(smartNVMeFixture), nil, 0, nil
		}
		return nil, []byte("unexpected device"), 2, nil
	}

	report := c.Poll(context.Background())
	if report.State != "ok" || report.CheckedAt != 1000 || len(report.Drives) != 2 {
		t.Fatalf("report = %+v", report)
	}
	wantCalls := [][]string{
		{"/usr/bin/smartctl", "--scan", "-j"},
		{"/usr/bin/smartctl", "-j", "-a", "-d", "sat", "/dev/sda"},
		{"/usr/bin/smartctl", "-j", "-a", "-d", "nvme", "/dev/nvme0"},
	}
	if len(calls) != len(wantCalls) {
		t.Fatalf("calls = %v", calls)
	}
	for i := range wantCalls {
		if !slices.Equal(calls[i], wantCalls[i]) {
			t.Errorf("call %d = %v, want %v", i, calls[i], wantCalls[i])
		}
	}
	ata := report.Drives[0]
	if ata.Device != "/dev/sda" || ata.Health != "passed" || ata.TemperatureC == nil || *ata.TemperatureC != 42 ||
		ata.WearPercent == nil || *ata.WearPercent != 12 || ata.ReallocatedSectors == nil || *ata.ReallocatedSectors != 8 {
		t.Fatalf("ATA drive = %+v", ata)
	}

	snap := c.Snapshot()
	snap.Drives[0].Device = "mutated"
	*snap.Drives[0].TemperatureC = 999
	again := c.Snapshot()
	if again.Drives[0].Device != "/dev/sda" || *again.Drives[0].TemperatureC != 42 {
		t.Fatalf("snapshot not deep-copied: %+v", again.Drives[0])
	}
}

func TestSmartCollectorPermissionAndErrors(t *testing.T) {
	t.Run("scan permission denied", func(t *testing.T) {
		c := newSmartCollector("", time.Hour, nil)
		c.goos = "linux"
		c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
		c.run = func(context.Context, string, ...string) ([]byte, []byte, int, error) {
			return nil, []byte("Permission denied"), 2, nil
		}
		report := c.Poll(context.Background())
		if report.State != "permission_denied" || report.Remedy != smartPermissionRemedy("linux") {
			t.Fatalf("report = %+v", report)
		}
		if !strings.Contains(report.Message, "smartctl --scan failed") {
			t.Fatalf("message = %q", report.Message)
		}
	})

	t.Run("scan garbage JSON", func(t *testing.T) {
		c := newSmartCollector("", time.Hour, nil)
		c.goos = "linux"
		c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
		c.run = func(context.Context, string, ...string) ([]byte, []byte, int, error) {
			return []byte("garbage"), nil, 0, nil
		}
		report := c.Poll(context.Background())
		if report.State != "error" || report.Remedy != smartDriveErrorRemedy || report.Message == "" {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("partial permission", func(t *testing.T) {
		c := newSmartCollector("", time.Hour, nil)
		c.goos = "linux"
		c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
		c.run = func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if slices.Contains(args, "--scan") {
				return []byte(`{"devices":[{"name":"/dev/sda","type":"sat"},{"name":"/dev/sdb","type":"sat"}]}`), nil, 0, nil
			}
			if slices.Contains(args, "/dev/sda") {
				return []byte(smartATAFixture), nil, 0, nil
			}
			return nil, []byte("Permission denied"), 2, nil
		}
		report := c.Poll(context.Background())
		if report.State != "ok" || len(report.Drives) != 2 || !strings.Contains(report.Message, "1 of 2") {
			t.Fatalf("report = %+v", report)
		}
		if report.Remedy != smartPermissionRemedy("linux") {
			t.Fatalf("remedy = %q", report.Remedy)
		}
		bad := report.Drives[1]
		if bad.Device != "/dev/sdb" || bad.Health != "unknown" || bad.Error == "" || bad.Remedy != smartPermissionRemedy("linux") {
			t.Fatalf("failed drive = %+v", bad)
		}
	})

	t.Run("all permission", func(t *testing.T) {
		c := newSmartCollector("", time.Hour, nil)
		c.goos = "linux"
		c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
		c.run = func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if slices.Contains(args, "--scan") {
				return []byte(`{"devices":[{"name":"/dev/sda","type":"sat"}]}`), nil, 0, nil
			}
			return nil, []byte("Access is denied"), 2, nil
		}
		report := c.Poll(context.Background())
		if report.State != "permission_denied" || report.Remedy != smartPermissionRemedy("linux") || len(report.Drives) != 1 {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("all non-permission", func(t *testing.T) {
		c := newSmartCollector("", time.Hour, nil)
		c.goos = "linux"
		c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
		c.run = func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if slices.Contains(args, "--scan") {
				return []byte(`{"devices":[{"name":"/dev/sda"}]}`), nil, 0, nil
			}
			return []byte("not-json"), nil, 0, nil
		}
		report := c.Poll(context.Background())
		if report.State != "error" || report.Remedy != smartDriveErrorRemedy || len(report.Drives) != 1 || report.Drives[0].Error == "" {
			t.Fatalf("report = %+v", report)
		}
	})
}

func TestSmartCollectorPermissionWithParseableJSON(t *testing.T) {
	t.Run("scan stderr permission with parseable devices", func(t *testing.T) {
		c := newSmartCollector("", time.Hour, nil)
		c.goos = "linux"
		c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
		c.run = func(context.Context, string, ...string) ([]byte, []byte, int, error) {
			return []byte(`{"devices":[]}`), []byte("Permission denied"), 2, nil
		}
		report := c.Poll(context.Background())
		if report.State != "permission_denied" || report.Remedy != smartPermissionRemedy("linux") {
			t.Fatalf("report = %+v", report)
		}
		if !strings.Contains(report.Message, "Permission denied") {
			t.Fatalf("message = %q", report.Message)
		}
	})

	t.Run("scan JSON messages permission with parseable devices", func(t *testing.T) {
		c := newSmartCollector("", time.Hour, nil)
		c.goos = "linux"
		c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
		c.run = func(context.Context, string, ...string) ([]byte, []byte, int, error) {
			return []byte(`{"smartctl":{"exit_status":2,"messages":[{"string":"Smartctl open device: /dev/sda failed: Permission denied","severity":"error"}]},"devices":[]}`), nil, 2, nil
		}
		report := c.Poll(context.Background())
		if report.State != "permission_denied" || report.Remedy != smartPermissionRemedy("linux") {
			t.Fatalf("report = %+v", report)
		}
		if !strings.Contains(report.Message, "Permission denied") {
			t.Fatalf("message = %q", report.Message)
		}
	})

	for _, tc := range []struct {
		name    string
		stdout  string
		stderr  string
		exit    int
		message string
	}{
		{
			name:    "drive stderr permission with parseable JSON",
			stdout:  `{"model_name":"USB Disk","smart_status":{"passed":true}}`,
			stderr:  "Permission denied",
			exit:    2,
			message: "Permission denied",
		},
		{
			name:    "drive JSON messages permission with parseable JSON",
			stdout:  `{"model_name":"USB Disk","smartctl":{"messages":[{"string":"Smartctl open device failed: Permission denied","severity":"error"}]}}`,
			exit:    2,
			message: "Permission denied",
		},
		{
			name:    "drive JSON messages permission without model",
			stdout:  `{"smartctl":{"messages":[{"string":"Smartctl open device failed: Permission denied","severity":"error"}]}}`,
			exit:    2,
			message: "Permission denied",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newSmartCollector("", time.Hour, nil)
			c.goos = "linux"
			c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
			c.run = func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
				if slices.Contains(args, "--scan") {
					return []byte(`{"devices":[{"name":"/dev/sda"}]}`), nil, 0, nil
				}
				return []byte(tc.stdout), []byte(tc.stderr), tc.exit, nil
			}
			report := c.Poll(context.Background())
			if report.State != "permission_denied" || report.Remedy != smartPermissionRemedy("linux") || len(report.Drives) != 1 {
				t.Fatalf("report = %+v", report)
			}
			d := report.Drives[0]
			if d.Health != "unknown" || d.Error == "" || d.Remedy != smartPermissionRemedy("linux") {
				t.Fatalf("drive = %+v", d)
			}
			if !strings.Contains(d.Error, tc.message) {
				t.Fatalf("drive error = %q, want %q", d.Error, tc.message)
			}
		})
	}
}

func TestSmartCollectorNonPermissionExitWithValidJSON(t *testing.T) {
	c := newSmartCollector("", time.Hour, nil)
	c.goos = "linux"
	c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
	c.run = func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if slices.Contains(args, "--scan") {
			return []byte(`{"devices":[{"name":"/dev/sda"}]}`), nil, 0, nil
		}
		return []byte(smartATAFixture), nil, 2, nil
	}
	report := c.Poll(context.Background())
	if report.State != "ok" || len(report.Drives) != 1 || report.Drives[0].Health != "passed" || report.Drives[0].Error != "" {
		t.Fatalf("report = %+v", report)
	}
}

func TestSmartCollectorRetriesWithoutType(t *testing.T) {
	t.Run("retries once without -d", func(t *testing.T) {
		var driveCalls [][]string
		c := newSmartCollector("", time.Hour, nil)
		c.goos = "linux"
		c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
		c.run = func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if slices.Contains(args, "--scan") {
				return []byte(`{"devices":[{"name":"/dev/sda","type":"sat"}]}`), nil, 0, nil
			}
			driveCalls = append(driveCalls, slices.Clone(args))
			if slices.Contains(args, "-d") {
				return []byte("not-json"), nil, 0, nil
			}
			return []byte(smartATAFixture), nil, 0, nil
		}
		report := c.Poll(context.Background())
		if report.State != "ok" || len(report.Drives) != 1 || report.Drives[0].Health != "passed" {
			t.Fatalf("report = %+v", report)
		}
		if len(driveCalls) != 2 ||
			!slices.Equal(driveCalls[0], []string{"-j", "-a", "-d", "sat", "/dev/sda"}) ||
			!slices.Equal(driveCalls[1], []string{"-j", "-a", "/dev/sda"}) {
			t.Fatalf("drive calls = %v", driveCalls)
		}
	})

	t.Run("valid first JSON no retry", func(t *testing.T) {
		driveCalls := 0
		c := newSmartCollector("", time.Hour, nil)
		c.goos = "linux"
		c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
		c.run = func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if slices.Contains(args, "--scan") {
				return []byte(`{"devices":[{"name":"/dev/sda","type":"sat"}]}`), nil, 0, nil
			}
			driveCalls++
			return []byte(smartATAFixture), nil, 0, nil
		}
		report := c.Poll(context.Background())
		if report.State != "ok" || driveCalls != 1 {
			t.Fatalf("report=%+v driveCalls=%d", report, driveCalls)
		}
	})
}

func TestSmartCollectorTimeout(t *testing.T) {
	old := smartCommandTimeout
	smartCommandTimeout = 20 * time.Millisecond
	t.Cleanup(func() { smartCommandTimeout = old })

	c := newSmartCollector("", time.Hour, nil)
	c.goos = "linux"
	c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
	c.run = func(ctx context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if slices.Contains(args, "--scan") {
			return []byte(`{"devices":[{"name":"/dev/sda"}]}`), nil, 0, nil
		}
		<-ctx.Done()
		return nil, nil, 0, ctx.Err()
	}
	start := time.Now()
	report := c.Poll(context.Background())
	if time.Since(start) > time.Second {
		t.Fatalf("poll took %s", time.Since(start))
	}
	if len(report.Drives) != 1 {
		t.Fatalf("report = %+v", report)
	}
	d := report.Drives[0]
	lower := strings.ToLower(d.Error)
	if d.Health != "unknown" || (!strings.Contains(lower, "deadline") && !strings.Contains(lower, "timeout")) || d.Remedy == "" {
		t.Fatalf("drive = %+v", d)
	}
}

func TestSmartCappedBuffer(t *testing.T) {
	b := newCappedBuffer(smartOutputLimit)
	if _, err := b.Write(make([]byte, smartOutputLimit)); err != nil {
		t.Fatalf("write at limit: %v", err)
	}
	if b.Len() != smartOutputLimit {
		t.Fatalf("len = %d", b.Len())
	}
	if _, err := b.Write([]byte("x")); err == nil {
		t.Fatal("write beyond limit must error")
	}
	if b.Len() > smartOutputLimit {
		t.Fatalf("retained %d bytes, limit %d", b.Len(), smartOutputLimit)
	}
}

func TestSmartCollectorLogTransitionsDedup(t *testing.T) {
	old := slog.Default()
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	c := newSmartCollector("", time.Hour, nil)
	c.goos = "linux"
	c.lookPath = func(string) (string, error) { return "", errors.New("not found") }
	c.Poll(context.Background())
	c.Poll(context.Background())
	if got := strings.Count(buf.String(), `"msg":"smart status"`); got != 1 {
		t.Fatalf("missing_tool status logs = %d, want 1:\n%s", got, buf.String())
	}
	if !strings.Contains(buf.String(), `"state":"missing_tool"`) {
		t.Fatalf("missing state log:\n%s", buf.String())
	}

	c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
	c.run = func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if slices.Contains(args, "--scan") {
			return []byte(`{"devices":[{"name":"/dev/sda","type":"sat"}]}`), nil, 0, nil
		}
		return []byte(`{"model_name":"X","smart_status":{"passed":false},"temperature":{"current":40},"ata_smart_attributes":{"table":[{"id":5,"raw":{"value":1}}]}}`), nil, 0, nil
	}
	c.Poll(context.Background())
	c.Poll(context.Background())

	out := buf.String()
	if got := strings.Count(out, `"msg":"smart status"`); got != 2 {
		t.Fatalf("total status logs = %d, want 2:\n%s", got, out)
	}
	if got := strings.Count(out, `"msg":"smart drive"`); got != 1 {
		t.Fatalf("drive alert logs = %d, want 1:\n%s", got, out)
	}
	if strings.Contains(out, `"token"`) || strings.Contains(strings.ToLower(out), "serial") {
		t.Fatalf("unexpected sensitive field in logs:\n%s", out)
	}
}

func TestSmartCollectorRunNoOverlap(t *testing.T) {
	c := newSmartCollector("", 5*time.Millisecond, nil)
	c.goos = "linux"
	c.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
	started := make(chan struct{}, 100)
	release := make(chan struct{})
	var calls, active, maxActive atomic.Int32
	c.run = func(ctx context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
		cur := active.Add(1)
		defer active.Add(-1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		n := calls.Add(1)
		started <- struct{}{}
		if n == 1 {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, nil, 0, ctx.Err()
			}
		}
		return []byte(`{"devices":[]}`), nil, 0, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first poll did not start")
	}
	time.Sleep(20 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		cancel()
		<-done
		t.Fatalf("concurrent/unexpected polls = %d, want 1", got)
	}
	close(release)
	select {
	case <-started:
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("second poll did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop on cancel")
	}
	if maxActive.Load() != 1 {
		t.Fatalf("max concurrent runs = %d, want 1", maxActive.Load())
	}
}

func TestAgentSmartDisabledAndAttach(t *testing.T) {
	dir := t.TempDir()
	disabledPath := filepath.Join(dir, "disabled.json")
	a := New(Config{StatusFile: disabledPath})
	if a.smart != nil {
		t.Fatal("zero interval should disable collector")
	}
	data, err := os.ReadFile(disabledPath)
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	if !bytes.Contains(data, []byte(`"smart_state": "disabled"`)) {
		t.Fatalf("status missing disabled smart state:\n%s", data)
	}
	m := a.attachSmart(protocol.Metrics{CPU: 1})
	if m.Smart != nil || m.CPU != 1 {
		t.Fatalf("disabled attach = %+v", m)
	}

	enabledPath := filepath.Join(dir, "enabled.json")
	a2 := New(Config{SmartInterval: time.Minute, StatusFile: enabledPath})
	if a2.smart == nil {
		t.Fatal("expected collector when interval > 0")
	}
	a2.smart.goos = "linux"
	a2.smart.lookPath = func(string) (string, error) { return "/usr/bin/smartctl", nil }
	a2.smart.run = func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if slices.Contains(args, "--scan") {
			return []byte(`{"devices":[]}`), nil, 0, nil
		}
		return nil, nil, 2, errors.New("unexpected")
	}
	a2.smart.Poll(context.Background())
	m = a2.attachSmart(protocol.Metrics{CPU: 2})
	if m.Smart == nil || m.Smart.State != "ok" || m.CPU != 2 {
		t.Fatalf("attached metrics = %+v smart=%+v", m, m.Smart)
	}
}
