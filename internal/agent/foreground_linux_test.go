//go:build linux

package agent

import (
	"context"
	"os"
	"testing"

	"github.com/jezek/xgb/xproto"
)

func TestForegroundCardinal(t *testing.T) {
	got, err := foregroundCardinal(&xproto.GetPropertyReply{Format: 32, Value: []byte{0x78, 0x56, 0x34, 0x12}})
	if err != nil || got != 0x12345678 {
		t.Fatalf("foregroundCardinal = %#x, %v; want 0x12345678", got, err)
	}
	if _, err := foregroundCardinal(nil); err == nil {
		t.Fatal("nil reply should error")
	}
	if _, err := foregroundCardinal(&xproto.GetPropertyReply{Format: 8, Value: []byte{1, 2, 3, 4}}); err == nil {
		t.Fatal("non-32-bit value should error")
	}
}

func TestProcessNameForPID(t *testing.T) {
	name, err := processNameForPID(os.Getpid())
	if err != nil || name == "" || name == "." || name == "/" {
		t.Fatalf("processNameForPID(self) = %q err=%v", name, err)
	}
	if _, err := processNameForPID(-1); err == nil {
		t.Fatal("invalid pid should error")
	}
	if _, err := processNameForPID(1 << 30); err == nil {
		t.Fatal("missing pid should error")
	}
}

func TestPlatformForegroundNoDisplay(t *testing.T) {
	t.Setenv("DISPLAY", "")
	if got, err := platformForeground(context.Background()); err == nil || got != "" {
		t.Fatalf("platformForeground without DISPLAY = %q err=%v, want error", got, err)
	}
}
