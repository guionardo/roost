package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

func TestStatusWriterAndFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	cfg := Config{
		Version:       "v1.2.3",
		ServerURL:     "ws://example:8080/agent/ws",
		Token:         "secret-token-must-not-appear",
		UpdateChannel: "stable",
		LogFile:       filepath.Join(dir, "agent.log"),
		StatusFile:    path,
	}
	sw := newStatusWriter(path, cfg)
	if sw == nil {
		t.Fatal("expected status writer")
	}
	sw.SetConnected()
	sw.SetMetrics(protocol.Metrics{IdleSeconds: 12.5, Foreground: "Terminal"}, "")
	sw.SetUpdate(protocol.UpdateStatus{Status: "failed", Current: "v1.2.3", Target: "v1.3.0", Error: "boom"})
	sw.SetSmart(protocol.SmartReport{State: "ok", CheckedAt: 123, Drives: []protocol.SmartDrive{{Device: "/dev/sda", Health: "passed"}, {Device: "/dev/sdb", Health: "failed"}}})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	if strings.Contains(string(data), "secret-token-must-not-appear") {
		t.Fatal("status file must not contain the token")
	}
	var st RuntimeStatus
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Version != "v1.2.3" || st.Server != cfg.ServerURL || st.Channel != "stable" {
		t.Fatalf("status header = %+v", st)
	}
	if !st.Connected || st.IdleSeconds != 12.5 || st.UpdateStatus != "failed" || st.UpdateError != "boom" || st.UpdateTarget != "v1.3.0" {
		t.Fatalf("status body = %+v", st)
	}
	if st.PID != os.Getpid() || st.StatusFile != path || st.LogFile != cfg.LogFile {
		t.Fatalf("status paths/pid = %+v", st)
	}
	if st.SmartState != "ok" || st.SmartCheckedAt != 123 || st.SmartDriveCount != 2 {
		t.Fatalf("smart status = %+v", st)
	}
	if !strings.Contains(string(data), `"smart_state": "ok"`) || !strings.Contains(string(data), `"smart_checked_at": 123`) || !strings.Contains(string(data), `"smart_drive_count": 2`) {
		t.Fatalf("status file missing smart fields:\n%s", data)
	}

	sw.SetMetrics(protocol.Metrics{IdleSeconds: -1, Foreground: "Terminal"}, "idle helper state missing")
	out := FormatStatus(StatusOptions{
		StatusFile:   path,
		LogFile:      cfg.LogFile,
		Server:       "ws://fallback",
		Channel:      "beta",
		TokenPresent: false,
		Version:      "dev",
		Now:          time.Unix(0, st.UpdatedAt).Add(time.Second),
	})
	for _, want := range []string{
		"version: v1.2.3",
		"server: " + cfg.ServerURL,
		"channel: stable",
		"token: missing",
		"connected",
		"idle: unknown (idle helper state missing)",
		"foreground: Terminal",
		"smart: ok (2 drives)",
		"update: failed current=v1.2.3 target=v1.3.0 error=boom",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("FormatStatus missing %q:\n%s", want, out)
		}
	}
}

func TestFormatStatusSmartRemediation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	sw := newStatusWriter(path, Config{Version: "v1", StatusFile: path})
	sw.SetSmart(protocol.SmartReport{
		State:   "missing_tool",
		Message: "smartctl not found (smartctl)",
		Remedy:  "Install smartmontools 7.0+ ...",
	})
	out := FormatStatus(StatusOptions{StatusFile: path, Now: time.Now()})
	if !strings.Contains(out, "smart: missing_tool — smartctl not found (smartctl) [Install smartmontools 7.0+") {
		t.Fatalf("missing_tool line absent:\n%s", out)
	}

	sw.SetSmart(protocol.SmartReport{State: "disabled"})
	out = FormatStatus(StatusOptions{StatusFile: path, Now: time.Now()})
	if !strings.Contains(out, "smart: disabled") {
		t.Fatalf("disabled line absent:\n%s", out)
	}

	sw.SetSmart(protocol.SmartReport{
		State:   "ok",
		Message: "1 of 2 drives reported errors",
		Drives:  []protocol.SmartDrive{{Device: "/dev/sda"}, {Device: "/dev/sdb"}},
	})
	out = FormatStatus(StatusOptions{StatusFile: path, Now: time.Now()})
	if !strings.Contains(out, "smart: ok (2 drives) — 1 of 2 drives reported errors") {
		t.Fatalf("partial ok line absent:\n%s", out)
	}
}

func TestFormatStatusLegacyMissingSmart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	_ = newStatusWriter(path, Config{Version: "v1", StatusFile: path})
	out := FormatStatus(StatusOptions{StatusFile: path, Now: time.Now()})
	if !strings.Contains(out, "smart: unknown (not collected yet)") {
		t.Fatalf("legacy smart line absent:\n%s", out)
	}
}

func TestFormatStatusMissingAndStale(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	out := FormatStatus(StatusOptions{StatusFile: path, LogFile: filepath.Join(dir, "agent.log"), Server: "ws://fallback", Channel: "stable", TokenPresent: true, Version: "dev", Now: time.Now()})
	for _, want := range []string{"version: dev", "server: ws://fallback", "token: present", "no status file"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing-file output missing %q:\n%s", want, out)
		}
	}

	old := time.Now().Add(-5 * time.Minute)
	sw := newStatusWriter(path, Config{Version: "v1", ServerURL: "ws://srv", UpdateChannel: "stable", StatusFile: path})
	sw.mu.Lock()
	sw.state.UpdatedAt = old.UnixNano()
	sw.state.Connected = true
	sw.mu.Unlock()
	if err := sw.write(); err != nil {
		t.Fatalf("write: %v", err)
	}
	out = FormatStatus(StatusOptions{StatusFile: path, Now: time.Now()})
	if !strings.Contains(out, "stale") {
		t.Fatalf("expected stale state:\n%s", out)
	}

	sw.SetDisconnected(errors.New("dial failed"))
	out = FormatStatus(StatusOptions{StatusFile: path, Now: time.Now()})
	if !strings.Contains(out, "dial failed") || !strings.Contains(out, "disconnected") {
		t.Fatalf("expected disconnect error:\n%s", out)
	}
}
