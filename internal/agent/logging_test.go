package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotatingWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	w, err := openRotatingWriter(path, 64, 2)
	if err != nil {
		t.Fatalf("openRotatingWriter: %v", err)
	}
	for i := range 20 {
		if _, err := fmt.Fprintf(w, "line-%02d-xxxxxxxx\n", i); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	for _, name := range []string{path, path + ".1", path + ".2"} {
		if _, err := os.Stat(name); err != nil {
			t.Fatalf("%s missing: %v", name, err)
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatalf("unexpected extra backup: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read current: %v", err)
	}
	if !strings.Contains(string(b), "line-19") {
		t.Fatalf("current log missing latest line: %q", b)
	}
}

func TestLogTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(path+".1", []byte("old\n"), 0o600); err != nil {
		t.Fatalf("write backup: %v", err)
	}
	if err := os.WriteFile(path, []byte("new\n"), 0o600); err != nil {
		t.Fatalf("write current: %v", err)
	}
	a := &Agent{cfg: Config{LogFile: path, LogBackups: 1}}
	chunk := a.logTail(100)
	if chunk.Content != "old\nnew\n" || chunk.Truncated {
		t.Fatalf("chunk = %+v", chunk)
	}
	chunk = a.logTail(4)
	if chunk.Content != "new\n" || !chunk.Truncated || chunk.Size != 8 {
		t.Fatalf("tail chunk = %+v", chunk)
	}
}
