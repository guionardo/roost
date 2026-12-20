package agent

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode"
)

const maxForegroundNameRunes = 80

var foregroundTimeout = 2 * time.Second

var getForeground = platformForeground

var (
	foregroundMu       sync.Mutex
	foregroundInFlight bool
)

type foregroundResult struct {
	name string
	err  error
}

// collectForeground returns a best-effort foreground application/process name.
// It never returns window titles, arguments, or file paths, and failures map to
// an empty string so metrics collection is unaffected.
func collectForeground(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, foregroundTimeout)
	defer cancel()

	foregroundMu.Lock()
	if foregroundInFlight {
		foregroundMu.Unlock()
		return ""
	}
	foregroundInFlight = true
	foregroundMu.Unlock()

	done := make(chan foregroundResult, 1)
	go func() {
		name, err := getForeground(ctx)
		foregroundMu.Lock()
		foregroundInFlight = false
		foregroundMu.Unlock()
		if err != nil {
			done <- foregroundResult{err: err}
			return
		}
		done <- foregroundResult{name: normalizeForegroundName(name)}
	}()

	select {
	case result := <-done:
		if result.err != nil {
			return ""
		}
		return result.name
	case <-ctx.Done():
		return ""
	}
}

func normalizeForegroundName(raw string) string {
	raw = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	name := strings.Join(strings.Fields(raw), " ")
	runes := []rune(name)
	if len(runes) > maxForegroundNameRunes {
		name = string(runes[:maxForegroundNameRunes])
	}
	return strings.TrimSpace(name)
}
