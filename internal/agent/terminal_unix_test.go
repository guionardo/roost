//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartPTYRunsShellAndReportsExit(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "shell.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho hello-roost\nexit 3\n"), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	t.Setenv("SHELL", script)

	p, err := startPTY(80, 24)
	if err != nil {
		t.Fatalf("startPTY: %v", err)
	}
	defer p.Close()

	var out strings.Builder
	buf := make([]byte, 1024)
	for {
		n, err := p.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if !strings.Contains(out.String(), "hello-roost") {
		t.Fatalf("output = %q", out.String())
	}
	if code := p.Wait(); code != 3 {
		t.Fatalf("exit code = %d, want 3", code)
	}
}
