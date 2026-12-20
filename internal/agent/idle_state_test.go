package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestIdleHelperStateRoundTripAndFreshness(t *testing.T) {
	dir := t.TempDir()
	written := time.Now()
	state := idleHelperState{
		Version:         idleHelperStateVersion,
		SessionID:       2,
		WrittenUnixNano: written.UnixNano(),
		IdleMillis:      1000,
		Foreground:      "Terminal",
		PID:             42,
	}
	if err := writeIdleHelperState(dir, state); err != nil {
		t.Fatalf("write idle state: %v", err)
	}
	path := idleHelperStatePath(dir, 2)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read idle state: %v", err)
	}
	var got idleHelperState
	if err := json.Unmarshal(data, &got); err != nil || got != state {
		t.Fatalf("state = %+v, %v; want %+v", got, err, state)
	}

	idle, err := parseIdleHelperState(data, written.Add(2*time.Second))
	if err != nil {
		t.Fatalf("parse fresh: %v", err)
	}
	if idle != 3*time.Second {
		t.Fatalf("idle = %v, want 3s", idle)
	}
	full, _, err := parseIdleHelperStateFull(data, written.Add(2*time.Second))
	if err != nil || full.Foreground != "Terminal" {
		t.Fatalf("full state = %+v err=%v, want foreground Terminal", full, err)
	}
	legacy := []byte(`{"version":1,"session_id":2,"written_unix_nano":` + fmt.Sprint(written.UnixNano()) + `,"idle_millis":1000}`)
	full, idle, err = parseIdleHelperStateFull(legacy, written.Add(2*time.Second))
	if err != nil || idle != 3*time.Second || full.Foreground != "" {
		t.Fatalf("legacy state = %+v idle=%v err=%v", full, idle, err)
	}

	if _, err := parseIdleHelperState(data, written.Add(idleHelperMaxAge+time.Second)); err == nil {
		t.Fatal("stale state should error")
	}
	if _, err := parseIdleHelperState(data, written.Add(-10*time.Second)); err == nil {
		t.Fatal("future state should error")
	}

	state.IdleMillis = -1
	neg, _ := json.Marshal(state)
	if _, err := parseIdleHelperState(neg, written); err == nil {
		t.Fatal("negative idle should error")
	}
	state.IdleMillis = 0
	state.Version = 99
	badVersion, _ := json.Marshal(state)
	if _, err := parseIdleHelperState(badVersion, written); err == nil {
		t.Fatal("bad version should error")
	}
	if _, err := parseIdleHelperState([]byte("not json"), written); err == nil {
		t.Fatal("bad json should error")
	}

	other := idleHelperStatePath(dir, 3)
	if other == path {
		t.Fatal("different sessions must use different files")
	}
}
