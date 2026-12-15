package agent

import (
	"encoding/binary"
	"errors"
	"time"
)

const (
	wtsSessionInfoEx        = 25
	wtsInfoExMinLen         = 208
	wtsInfoExLastInputOff   = 192
	wtsInfoExCurrentTimeOff = 200
)

func parseWTSIdle(buf []byte) (time.Duration, error) {
	if len(buf) < wtsInfoExMinLen {
		return 0, errors.New("WTSINFOEXW: buffer too short")
	}
	if level := binary.LittleEndian.Uint32(buf[0:4]); level != 1 {
		return 0, errors.New("WTSINFOEXW: unsupported level")
	}
	lastInput := int64(binary.LittleEndian.Uint64(buf[wtsInfoExLastInputOff : wtsInfoExLastInputOff+8]))
	current := int64(binary.LittleEndian.Uint64(buf[wtsInfoExCurrentTimeOff : wtsInfoExCurrentTimeOff+8]))
	if lastInput <= 0 || current < lastInput {
		return 0, errors.New("WTSINFOEXW: invalid input timestamps")
	}
	return time.Duration(current-lastInput) * 100 * time.Nanosecond, nil
}
