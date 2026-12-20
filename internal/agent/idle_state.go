package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	idleHelperStateVersion = 1
	idleHelperInterval     = 5 * time.Second
	idleHelperMaxAge       = 20 * time.Second
)

type idleHelperState struct {
	Version         int    `json:"version"`
	SessionID       uint32 `json:"session_id"`
	WrittenUnixNano int64  `json:"written_unix_nano"`
	IdleMillis      int64  `json:"idle_millis"`
	Foreground      string `json:"foreground,omitempty"`
	PID             int    `json:"pid,omitempty"`
}

func idleHelperStatePath(dir string, sessionID uint32) string {
	return filepath.Join(dir, fmt.Sprintf("session-%d.json", sessionID))
}

func writeIdleHelperState(dir string, state idleHelperState) error {
	if dir == "" {
		return errors.New("idle state directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create idle state directory: %w", err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	path := idleHelperStatePath(dir, state.SessionID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func parseIdleHelperState(data []byte, now time.Time) (time.Duration, error) {
	_, idle, err := parseIdleHelperStateFull(data, now)
	return idle, err
}

func parseIdleHelperStateFull(data []byte, now time.Time) (idleHelperState, time.Duration, error) {
	var st idleHelperState
	if err := json.Unmarshal(data, &st); err != nil {
		return idleHelperState{}, 0, fmt.Errorf("decode idle state: %w", err)
	}
	if st.Version != idleHelperStateVersion {
		return idleHelperState{}, 0, fmt.Errorf("unsupported idle state version %d", st.Version)
	}
	if st.IdleMillis < 0 {
		return idleHelperState{}, 0, errors.New("negative idle time in helper state")
	}
	written := time.Unix(0, st.WrittenUnixNano)
	age := now.Sub(written)
	if age > idleHelperMaxAge {
		return idleHelperState{}, 0, fmt.Errorf("idle helper state stale (%s old)", age.Round(time.Second))
	}
	if age < -5*time.Second {
		return idleHelperState{}, 0, errors.New("idle helper state timestamp is in the future")
	}
	if age < 0 {
		age = 0
	}
	return st, time.Duration(st.IdleMillis)*time.Millisecond + age, nil
}
