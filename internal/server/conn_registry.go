package server

import (
	"sync"
	"time"
)

type connEntry struct {
	username string
	role     Role
	expires  time.Time
	close    func()
	timer    *time.Timer
}

// connRegistry tracks authenticated browser WebSockets so maintenance can
// close non-admin sessions and every socket closes when its JWT expires.
type connRegistry struct {
	mu      sync.Mutex
	entries map[*connEntry]struct{}
}

func newConnRegistry() *connRegistry {
	return &connRegistry{entries: map[*connEntry]struct{}{}}
}

func (r *connRegistry) Add(username string, role Role, expires time.Time, closeFn func()) (remove func()) {
	e := &connEntry{username: username, role: role, expires: expires, close: closeFn}
	r.mu.Lock()
	r.entries[e] = struct{}{}
	if !expires.IsZero() {
		delay := max(time.Until(expires), 0)
		e.timer = time.AfterFunc(delay, func() {
			r.mu.Lock()
			if _, ok := r.entries[e]; !ok {
				r.mu.Unlock()
				return
			}
			delete(r.entries, e)
			r.mu.Unlock()
			if e.close != nil {
				e.close()
			}
		})
	}
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		if _, ok := r.entries[e]; ok {
			delete(r.entries, e)
			if e.timer != nil {
				e.timer.Stop()
			}
		}
		r.mu.Unlock()
	}
}

func (r *connRegistry) take(match func(*connEntry) bool) []*connEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	var taken []*connEntry
	for e := range r.entries {
		if !match(e) {
			continue
		}
		delete(r.entries, e)
		if e.timer != nil {
			e.timer.Stop()
		}
		taken = append(taken, e)
	}
	return taken
}

func closeConnEntries(entries []*connEntry) {
	for _, e := range entries {
		if e.close != nil {
			e.close()
		}
	}
}

// CloseNonAdmin removes and closes every non-admin connection outside the lock,
// so handlers can unregister without deadlocking.
func (r *connRegistry) CloseNonAdmin() {
	closeConnEntries(r.take(func(e *connEntry) bool { return e.role != RoleAdmin }))
}

func (r *connRegistry) closeExpired(now time.Time) {
	closeConnEntries(r.take(func(e *connEntry) bool {
		return !e.expires.IsZero() && !e.expires.After(now)
	}))
}
