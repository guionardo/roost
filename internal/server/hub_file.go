package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

var ErrFileTimeout = errors.New("file request timed out")

func (h *Hub) RegisterFileChannel(id string) chan protocol.Envelope {
	ch := make(chan protocol.Envelope, 4)
	h.mu.Lock()
	h.fileChannels[id] = ch
	h.mu.Unlock()
	return ch
}

func (h *Hub) UnregisterFileChannel(id string) {
	h.mu.Lock()
	delete(h.fileChannels, id)
	h.mu.Unlock()
}

func (h *Hub) deliverFileEnvelope(env protocol.Envelope) {
	h.mu.RLock()
	ch := h.fileChannels[env.ID]
	h.mu.RUnlock()
	if ch == nil {
		return
	}
	select {
	case ch <- env:
	default:
	}
}

// SendWait queues a frame for an agent and waits for queue capacity instead of dropping it.
func (h *Hub) SendWait(ctx context.Context, machineID string, msg []byte) error {
	h.mu.RLock()
	ac := h.agents[machineID]
	h.mu.RUnlock()
	if ac == nil {
		return ErrAgentOffline
	}
	select {
	case <-ac.done:
		return ErrAgentOffline
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	select {
	case ac.send <- msg:
		return nil
	case <-ac.done:
		return ErrAgentOffline
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Hub) RequestFileList(ctx context.Context, machineID, path string, ttl time.Duration) (protocol.FileListResult, error) {
	id := newRequestID()
	ch := h.RegisterFileChannel(id)
	defer h.UnregisterFileChannel(id)
	waitCtx := ctx
	if ttl > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, ttl)
		defer cancel()
	}
	if err := h.SendWait(waitCtx, machineID, protocol.Marshal(protocol.TypeFileList, id, protocol.FileListRequest{Path: path})); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return protocol.FileListResult{}, ErrFileTimeout
		}
		return protocol.FileListResult{}, err
	}
	select {
	case env := <-ch:
		if env.Type != protocol.TypeFileListResult {
			return protocol.FileListResult{}, fmt.Errorf("unexpected file response %q", env.Type)
		}
		var res protocol.FileListResult
		if err := protocol.Into(env, &res); err != nil {
			return protocol.FileListResult{}, err
		}
		return res, nil
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return protocol.FileListResult{}, ErrFileTimeout
		}
		return protocol.FileListResult{}, waitCtx.Err()
	}
}

func (h *Hub) RequestFileStat(ctx context.Context, machineID, path string, ttl time.Duration) (protocol.FileStatResult, error) {
	id := newRequestID()
	ch := h.RegisterFileChannel(id)
	defer h.UnregisterFileChannel(id)
	waitCtx := ctx
	if ttl > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, ttl)
		defer cancel()
	}
	if err := h.SendWait(waitCtx, machineID, protocol.Marshal(protocol.TypeFileStat, id, protocol.FileStatRequest{Path: path})); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return protocol.FileStatResult{}, ErrFileTimeout
		}
		return protocol.FileStatResult{}, err
	}
	select {
	case env := <-ch:
		if env.Type != protocol.TypeFileStatResult {
			return protocol.FileStatResult{}, fmt.Errorf("unexpected file response %q", env.Type)
		}
		var res protocol.FileStatResult
		if err := protocol.Into(env, &res); err != nil {
			return protocol.FileStatResult{}, err
		}
		return res, nil
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return protocol.FileStatResult{}, ErrFileTimeout
		}
		return protocol.FileStatResult{}, waitCtx.Err()
	}
}

func (h *Hub) requestFileRoots(ctx context.Context, machineID, typ string, payload any, ttl time.Duration) (protocol.FileRootsResult, error) {
	id := newRequestID()
	ch := h.RegisterFileChannel(id)
	defer h.UnregisterFileChannel(id)
	waitCtx := ctx
	if ttl > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, ttl)
		defer cancel()
	}
	if err := h.SendWait(waitCtx, machineID, protocol.Marshal(typ, id, payload)); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return protocol.FileRootsResult{}, ErrFileTimeout
		}
		return protocol.FileRootsResult{}, err
	}
	select {
	case env := <-ch:
		if env.Type != protocol.TypeFileRootsResult {
			return protocol.FileRootsResult{}, fmt.Errorf("unexpected file response %q", env.Type)
		}
		var res protocol.FileRootsResult
		if err := protocol.Into(env, &res); err != nil {
			return protocol.FileRootsResult{}, err
		}
		return res, nil
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return protocol.FileRootsResult{}, ErrFileTimeout
		}
		return protocol.FileRootsResult{}, waitCtx.Err()
	}
}

func (h *Hub) RequestFileRoots(ctx context.Context, machineID string, ttl time.Duration) (protocol.FileRootsResult, error) {
	return h.requestFileRoots(ctx, machineID, protocol.TypeFileRootsGet, struct{}{}, ttl)
}

func (h *Hub) SetFileRoots(ctx context.Context, machineID string, roots []string, ttl time.Duration) (protocol.FileRootsResult, error) {
	return h.requestFileRoots(ctx, machineID, protocol.TypeFileRootsSet, protocol.FileRootsSetRequest{Roots: roots}, ttl)
}
