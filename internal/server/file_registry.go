package server

import (
	"context"
	"errors"
	"sync"
	"time"
)

const maxActiveFileTransfers = 4

var (
	ErrFileTransferBusy     = errors.New("machine already has an active transfer")
	ErrTooManyFileTransfers = errors.New("too many active file transfers")
)

type activeFileTransfer struct {
	id        string
	machineID string
	username  string
	role      Role
	expires   time.Time
	cancel    context.CancelFunc
}

type fileRegistry struct {
	mu        sync.Mutex
	active    map[string]*activeFileTransfer
	byMachine map[string]string
}

func newFileRegistry() *fileRegistry {
	return &fileRegistry{
		active:    make(map[string]*activeFileTransfer),
		byMachine: make(map[string]string),
	}
}

func (r *fileRegistry) Reserve(parent context.Context, id, machineID, username string, role Role, expires time.Time) (context.Context, error) {
	ctx, cancel := context.WithCancel(parent)
	if !expires.IsZero() {
		ctx, cancel = context.WithDeadline(parent, expires)
	}
	r.mu.Lock()
	if _, ok := r.byMachine[machineID]; ok {
		r.mu.Unlock()
		cancel()
		return nil, ErrFileTransferBusy
	}
	if len(r.active) >= maxActiveFileTransfers {
		r.mu.Unlock()
		cancel()
		return nil, ErrTooManyFileTransfers
	}
	r.active[id] = &activeFileTransfer{
		id:        id,
		machineID: machineID,
		username:  username,
		role:      role,
		expires:   expires,
		cancel:    cancel,
	}
	r.byMachine[machineID] = id
	r.mu.Unlock()
	return ctx, nil
}

func (r *fileRegistry) Release(id string) {
	r.mu.Lock()
	entry := r.active[id]
	if entry != nil {
		delete(r.active, id)
		if r.byMachine[entry.machineID] == id {
			delete(r.byMachine, entry.machineID)
		}
	}
	r.mu.Unlock()
	if entry != nil {
		entry.cancel()
	}
}

func (r *fileRegistry) cancelEntries(match func(*activeFileTransfer) bool) {
	var cancels []context.CancelFunc
	r.mu.Lock()
	for id, entry := range r.active {
		if !match(entry) {
			continue
		}
		delete(r.active, id)
		if r.byMachine[entry.machineID] == id {
			delete(r.byMachine, entry.machineID)
		}
		cancels = append(cancels, entry.cancel)
	}
	r.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (r *fileRegistry) Cancel(id string) {
	r.cancelEntries(func(e *activeFileTransfer) bool { return e.id == id })
}

func (r *fileRegistry) CancelMachine(machineID string) {
	r.cancelEntries(func(e *activeFileTransfer) bool { return e.machineID == machineID })
}

func (r *fileRegistry) CancelNonAdmin() {
	r.cancelEntries(func(e *activeFileTransfer) bool { return e.role != RoleAdmin })
}

func (r *fileRegistry) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.active)
}
