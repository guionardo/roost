package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

const statusStaleAfter = 90 * time.Second

// RuntimeStatus is the local on-host diagnostic snapshot written by the agent.
// It deliberately contains no token or other credentials.
type RuntimeStatus struct {
	Version            string  `json:"version"`
	Server             string  `json:"server,omitempty"`
	Channel            string  `json:"channel,omitempty"`
	PID                int     `json:"pid,omitempty"`
	UpdatedAt          int64   `json:"updated_at,omitempty"`
	Connected          bool    `json:"connected"`
	LastConnectedAt    int64   `json:"last_connected_at,omitempty"`
	LastDisconnectedAt int64   `json:"last_disconnected_at,omitempty"`
	LastError          string  `json:"last_error,omitempty"`
	IdleSeconds        float64 `json:"idle_seconds"`
	IdleError          string  `json:"idle_error,omitempty"`
	Foreground         string  `json:"foreground,omitempty"`
	UpdateStatus       string  `json:"update_status,omitempty"`
	UpdateCurrent      string  `json:"update_current,omitempty"`
	UpdateTarget       string  `json:"update_target,omitempty"`
	UpdateError        string  `json:"update_error,omitempty"`
	UpdateAt           int64   `json:"update_at,omitempty"`
	SmartState         string  `json:"smart_state,omitempty"`
	SmartMessage       string  `json:"smart_message,omitempty"`
	SmartRemedy        string  `json:"smart_remedy,omitempty"`
	SmartCheckedAt     int64   `json:"smart_checked_at,omitempty"`
	SmartDriveCount    int     `json:"smart_drive_count,omitempty"`
	LogFile            string  `json:"log_file,omitempty"`
	StatusFile         string  `json:"status_file,omitempty"`
}

type statusWriter struct {
	mu    sync.Mutex
	path  string
	state RuntimeStatus
}

func DefaultStatusPath(logFile string) string {
	if logFile == "" {
		logFile = defaultLogPath()
	}
	return filepath.Join(filepath.Dir(logFile), "status.json")
}

func DefaultIdleDir(logFile string) string {
	if logFile == "" {
		logFile = defaultLogPath()
	}
	return filepath.Join(filepath.Dir(logFile), "idle")
}

func newStatusWriter(path string, cfg Config) *statusWriter {
	w := &statusWriter{path: path}
	if path == "" {
		return w
	}
	w.state = RuntimeStatus{
		Version:     cfg.Version,
		Server:      cfg.ServerURL,
		Channel:     updateChannel(cfg),
		PID:         os.Getpid(),
		IdleSeconds: -1,
		LogFile:     cfg.LogFile,
		StatusFile:  path,
		UpdatedAt:   time.Now().UnixNano(),
	}
	_ = w.write()
	return w
}

func (w *statusWriter) update(fn func(*RuntimeStatus)) {
	if w == nil || w.path == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state.UpdatedAt = time.Now().UnixNano()
	fn(&w.state)
	_ = w.writeLocked()
}

func (w *statusWriter) write() error {
	if w == nil || w.path == "" {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writeLocked()
}

func (w *statusWriter) writeLocked() error {
	if w.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(w.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(w.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := w.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, w.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (w *statusWriter) SetServer(server string) {
	w.update(func(s *RuntimeStatus) {
		s.Server = server
	})
}

func (w *statusWriter) SetConnected() {
	now := time.Now().UnixNano()
	w.update(func(s *RuntimeStatus) {
		s.Connected = true
		s.LastConnectedAt = now
		s.LastError = ""
	})
}

func (w *statusWriter) SetDisconnected(err error) {
	now := time.Now().UnixNano()
	w.update(func(s *RuntimeStatus) {
		s.Connected = false
		s.LastDisconnectedAt = now
		if err != nil {
			s.LastError = err.Error()
		}
	})
}

func (w *statusWriter) SetStopped() {
	now := time.Now().UnixNano()
	w.update(func(s *RuntimeStatus) {
		s.Connected = false
		s.LastDisconnectedAt = now
		s.LastError = ""
	})
}

func (w *statusWriter) SetMetrics(m protocol.Metrics, idleErr string) {
	w.update(func(s *RuntimeStatus) {
		s.IdleSeconds = m.IdleSeconds
		s.Foreground = m.Foreground
		if m.IdleSeconds >= 0 {
			s.IdleError = ""
			return
		}
		s.IdleError = idleErr
		if s.IdleError == "" {
			s.IdleError = "unknown"
		}
	})
}

func (w *statusWriter) SetUpdate(status protocol.UpdateStatus) {
	now := time.Now().UnixNano()
	w.update(func(s *RuntimeStatus) {
		s.UpdateStatus = status.Status
		s.UpdateCurrent = status.Current
		s.UpdateTarget = status.Target
		s.UpdateError = status.Error
		s.UpdateAt = now
	})
}

func (w *statusWriter) SetSmart(report protocol.SmartReport) {
	w.update(func(s *RuntimeStatus) {
		s.SmartState = report.State
		s.SmartMessage = report.Message
		s.SmartRemedy = report.Remedy
		s.SmartCheckedAt = report.CheckedAt
		s.SmartDriveCount = len(report.Drives)
	})
}

func readStatusFile(path string) (RuntimeStatus, error) {
	var st RuntimeStatus
	if path == "" {
		return st, os.ErrNotExist
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, fmt.Errorf("decode status file: %w", err)
	}
	return st, nil
}

type StatusOptions struct {
	StatusFile   string
	LogFile      string
	Server       string
	Channel      string
	Version      string
	TokenPresent bool
	Now          time.Time
}

func FormatStatus(opts StatusOptions) string {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	st, err := readStatusFile(opts.StatusFile)

	version := firstNonEmpty(opts.Version, "dev")
	server := opts.Server
	channel := opts.Channel
	logFile := opts.LogFile
	if err == nil {
		version = firstNonEmpty(st.Version, version)
		server = firstNonEmpty(st.Server, server)
		channel = firstNonEmpty(st.Channel, channel)
		logFile = firstNonEmpty(st.LogFile, logFile)
	}
	if logFile == "" {
		logFile = defaultLogPath()
	}

	var b strings.Builder
	fmt.Fprintf(&b, "version: %s\n", version)
	fmt.Fprintf(&b, "server: %s\n", firstNonEmpty(server, "unknown"))
	fmt.Fprintf(&b, "channel: %s\n", firstNonEmpty(channel, "unknown"))
	token := "missing"
	if opts.TokenPresent {
		token = "present"
	}
	fmt.Fprintf(&b, "token: %s\n", token)
	logState := "no"
	if _, statErr := os.Stat(logFile); statErr == nil {
		logState = "yes"
	}
	fmt.Fprintf(&b, "log_file: %s (exists=%s)\n", logFile, logState)
	if opts.StatusFile != "" {
		fmt.Fprintf(&b, "status_file: %s\n", opts.StatusFile)
	}
	if err != nil {
		fmt.Fprintf(&b, "runtime: no status file (%v)\n", err)
		return b.String()
	}

	updated := time.Unix(0, st.UpdatedAt)
	age := now.Sub(updated)
	fmt.Fprintf(&b, "runtime:\n")
	fmt.Fprintf(&b, "  updated: %s (%s ago)\n", updated.Format(time.RFC3339), age.Round(time.Second))
	switch {
	case age > statusStaleAfter:
		fmt.Fprintf(&b, "  state: stale (agent may not be running)\n")
	case st.Connected:
		fmt.Fprintf(&b, "  state: connected (pid %d)\n", st.PID)
	default:
		fmt.Fprintf(&b, "  state: disconnected (pid %d)\n", st.PID)
	}
	if st.LastConnectedAt != 0 {
		fmt.Fprintf(&b, "  last_connected_at: %s\n", time.Unix(0, st.LastConnectedAt).Format(time.RFC3339))
	}
	if st.LastDisconnectedAt != 0 {
		fmt.Fprintf(&b, "  last_disconnected_at: %s\n", time.Unix(0, st.LastDisconnectedAt).Format(time.RFC3339))
	}
	if st.LastError != "" {
		fmt.Fprintf(&b, "  last_error: %s\n", st.LastError)
	}
	if st.IdleSeconds < 0 || st.IdleError != "" {
		reason := st.IdleError
		if reason == "" {
			reason = "unknown"
		}
		fmt.Fprintf(&b, "  idle: unknown (%s)\n", reason)
	} else {
		fmt.Fprintf(&b, "  idle: %gs\n", st.IdleSeconds)
	}
	if st.Foreground != "" {
		fmt.Fprintf(&b, "  foreground: %s\n", st.Foreground)
	}
	switch st.SmartState {
	case "disabled":
		fmt.Fprintf(&b, "  smart: disabled\n")
	case "":
		fmt.Fprintf(&b, "  smart: unknown (not collected yet)\n")
	default:
		line := "  smart: " + st.SmartState
		if st.SmartState == "ok" {
			line += fmt.Sprintf(" (%d drives)", st.SmartDriveCount)
		}
		if st.SmartMessage != "" {
			line += " — " + st.SmartMessage
		}
		if st.SmartRemedy != "" {
			line += " [" + st.SmartRemedy + "]"
		}
		b.WriteString(line + "\n")
	}
	if st.UpdateStatus != "" {
		line := fmt.Sprintf("  update: %s", st.UpdateStatus)
		if st.UpdateCurrent != "" {
			line += " current=" + st.UpdateCurrent
		}
		if st.UpdateTarget != "" {
			line += " target=" + st.UpdateTarget
		}
		if st.UpdateError != "" {
			line += " error=" + st.UpdateError
		}
		if st.UpdateAt != 0 {
			line += " (" + relTimeText(now, time.Unix(0, st.UpdateAt)) + ")"
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func relTimeText(now, then time.Time) string {
	d := max(now.Sub(then), 0)
	return d.Round(time.Second).String() + " ago"
}
