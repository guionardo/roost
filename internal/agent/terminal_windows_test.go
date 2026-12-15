//go:build windows

package agent

import (
	"strings"
	"testing"
	"time"
)

func TestConPTYEcho(t *testing.T) {
	p, err := startPTY(80, 24)
	if err != nil {
		t.Fatalf("startPTY: %v", err)
	}
	defer func() {
		p.Close()
		p.Wait()
	}()

	if _, err := p.Write([]byte("echo conpty-ok\r\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	done := make(chan string, 1)
	go func() {
		var out strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := p.Read(buf)
			if n > 0 {
				out.Write(buf[:n])
				if strings.Contains(out.String(), "conpty-ok") {
					done <- out.String()
					return
				}
			}
			if err != nil {
				done <- out.String()
				return
			}
		}
	}()

	select {
	case got := <-done:
		if !strings.Contains(got, "conpty-ok") {
			t.Fatalf("ConPTY output missing echo: %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for ConPTY output")
	}
}
