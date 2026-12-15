package agent

import (
	"encoding/binary"
	"testing"
	"time"
)

func wtsBuffer(level uint32, lastInput, current int64) []byte {
	buf := make([]byte, 208)
	binary.LittleEndian.PutUint32(buf[0:4], level)
	binary.LittleEndian.PutUint64(buf[192:200], uint64(lastInput))
	binary.LittleEndian.PutUint64(buf[200:208], uint64(current))
	return buf
}

func TestParseWTSIdle(t *testing.T) {
	const base = int64(133000000000000000)
	// 30 s = 30e9 ns = 300_000_000 * 100 ns ticks.
	got, err := parseWTSIdle(wtsBuffer(1, base, base+300_000_000))
	if err != nil || got != 30*time.Second {
		t.Fatalf("got %v, %v; want 30s", got, err)
	}
	for name, buf := range map[string][]byte{
		"short":     make([]byte, 100),
		"bad level": wtsBuffer(2, base, base+300_000_000),
		"no input":  wtsBuffer(1, 0, base),
		"future":    wtsBuffer(1, base, base-1),
	} {
		if _, err := parseWTSIdle(buf); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}
