package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

func (h *Hub) SetAgentServerURL(ctx context.Context, machineID, endpoint string, ttl time.Duration) (protocol.ServerURLResult, error) {
	id := newRequestID()
	ch := h.RegisterFileChannel(id)
	defer h.UnregisterFileChannel(id)
	waitCtx := ctx
	if ttl > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, ttl)
		defer cancel()
	}
	if err := h.SendWait(waitCtx, machineID, protocol.Marshal(protocol.TypeSetServerURL, id, protocol.SetServerURLRequest{URL: endpoint})); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return protocol.ServerURLResult{}, ErrFileTimeout
		}
		return protocol.ServerURLResult{}, err
	}
	select {
	case env := <-ch:
		if env.Type != protocol.TypeServerURLResult {
			return protocol.ServerURLResult{}, fmt.Errorf("unexpected server URL response %q", env.Type)
		}
		var res protocol.ServerURLResult
		if err := protocol.Into(env, &res); err != nil {
			return protocol.ServerURLResult{}, err
		}
		return res, nil
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return protocol.ServerURLResult{}, ErrFileTimeout
		}
		return protocol.ServerURLResult{}, waitCtx.Err()
	}
}

func (s *Server) handleSetServerURL(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, ok := s.Store.Machine(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	if !s.Hub.IsOnline(id) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "machine offline"})
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if len(req.URL) > 2048 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server URL"})
		return
	}
	endpoint, err := protocol.ResolveAgentURL(req.URL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server URL: " + err.Error()})
		return
	}
	res, err := s.Hub.SetAgentServerURL(r.Context(), m.ID, endpoint, 10*time.Second)
	if err != nil {
		switch {
		case errors.Is(err, ErrAgentOffline):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "machine offline"})
		case errors.Is(err, ErrFileTimeout):
			writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "agent did not answer in time"})
		case errors.Is(err, context.Canceled):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "request canceled"})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		}
		return
	}
	if res.Error != "" {
		status := http.StatusBadGateway
		if res.Code == protocol.FileErrInvalid {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"error": res.Error, "code": res.Code})
		return
	}
	if res.URL == "" {
		res.URL = endpoint
	}
	if res.Previous == "" {
		res.Previous = m.ServerURL
	}
	if _, err := s.Store.SetMachineServerURL(id, res.URL); err != nil {
		slog.Warn("save machine server url", "machine", id, "err", err)
	}
	slog.Info("agent server url changed", "machine", id, "user", usernameFrom(r.Context()), "url", res.URL, "previous", res.Previous)
	writeJSON(w, http.StatusOK, res)
}
