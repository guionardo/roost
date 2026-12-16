package agent

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"

	"github.com/guionardo/roost/internal/protocol"
)

const (
	defaultLogMaxSize = 2 << 20
	defaultLogBackups = 3
)

type rotatingWriter struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	backups int
	file    *os.File
	size    int64
}

func openRotatingWriter(path string, maxSize int64, backups int) (*rotatingWriter, error) {
	if maxSize <= 0 {
		maxSize = defaultLogMaxSize
	}
	if backups < 0 {
		backups = defaultLogBackups
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	w := &rotatingWriter{path: path, maxSize: maxSize, backups: backups}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *rotatingWriter) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.file = f
	w.size = info.Size()
	return nil
}

func (w *rotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxSize {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingWriter) rotate() error {
	if err := w.file.Sync(); err != nil {
		return err
	}
	if err := w.file.Close(); err != nil {
		return err
	}
	w.file = nil
	if w.backups == 0 {
		if err := os.Remove(w.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return w.open()
	}
	if err := os.Remove(w.path + "." + strconv.Itoa(w.backups)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for i := w.backups - 1; i >= 1; i-- {
		from := w.path + "." + strconv.Itoa(i)
		to := w.path + "." + strconv.Itoa(i+1)
		if err := os.Rename(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return w.open()
}

func (w *rotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Sync()
	if closeErr := w.file.Close(); err == nil {
		err = closeErr
	}
	w.file = nil
	return err
}

// SetupLogging installs a JSONL logger that rotates by size and also mirrors to
// stderr. The returned function flushes and closes the log file.
func SetupLogging(cfg Config) (func(), error) {
	path := cfg.LogFile
	if path == "" {
		path = defaultLogPath()
	}
	writer, err := openRotatingWriter(path, cfg.LogMaxSize, cfg.LogBackups)
	if err != nil {
		return nil, fmt.Errorf("open log %s: %w", path, err)
	}
	handler := slog.NewJSONHandler(io.MultiWriter(writer, os.Stderr), &slog.HandlerOptions{Level: slog.LevelInfo})
	slog.SetDefault(slog.New(handler))
	return func() { _ = writer.Close() }, nil
}

// DefaultLogPath returns the platform default agent log path.
func DefaultLogPath() string { return defaultLogPath() }

func defaultLogPath() string {
	switch runtime.GOOS {
	case "windows":
		root := os.Getenv("ProgramData")
		if root == "" {
			root = os.Getenv("LOCALAPPDATA")
		}
		if root == "" {
			root = os.TempDir()
		}
		return filepath.Join(root, "Roost", "logs", "agent.log")
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, "Library", "Logs", "Roost", "agent.log")
		}
	default:
		if state := os.Getenv("XDG_STATE_HOME"); state != "" {
			return filepath.Join(state, "roost-agent", "agent.log")
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, ".local", "state", "roost-agent", "agent.log")
		}
	}
	return filepath.Join(os.TempDir(), "roost-agent.log")
}

func (a *Agent) logTail(maxBytes int) protocol.LogChunk {
	if maxBytes <= 0 {
		maxBytes = 64 << 10
	}
	if maxBytes > 256<<10 {
		maxBytes = 256 << 10
	}
	path := a.cfg.LogFile
	if path == "" {
		path = defaultLogPath()
	}
	backups := a.cfg.LogBackups
	if backups < 0 {
		backups = defaultLogBackups
	}
	files := make([]string, 0, backups+1)
	for i := backups; i >= 1; i-- {
		files = append(files, path+"."+strconv.Itoa(i))
	}
	files = append(files, path)

	var all []byte
	for _, file := range files {
		b, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return protocol.LogChunk{Error: err.Error()}
		}
		all = append(all, b...)
	}
	chunk := protocol.LogChunk{Size: int64(len(all))}
	if len(all) > maxBytes {
		all = all[len(all)-maxBytes:]
		chunk.Truncated = true
	}
	chunk.Content = string(all)
	return chunk
}
