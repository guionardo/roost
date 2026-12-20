package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

const (
	fileRequestTTL   = 5 * time.Second
	filePhaseTimeout = 10 * time.Second
	fileChunkTimeout = 30 * time.Second
	fileChunkSize    = 64 << 10
)

func fileErrorStatus(code string) int {
	switch code {
	case protocol.FileErrOutsideRoots, protocol.FileErrInvalid:
		return http.StatusBadRequest
	case protocol.FileErrNotFound:
		return http.StatusNotFound
	case protocol.FileErrPermission:
		return http.StatusForbidden
	case protocol.FileErrExists, protocol.FileErrCancelled:
		return http.StatusConflict
	case protocol.FileErrTooLarge:
		return http.StatusRequestEntityTooLarge
	case protocol.FileErrBusy:
		return http.StatusTooManyRequests
	default:
		return http.StatusBadGateway
	}
}

func writeFileError(w http.ResponseWriter, code, message string) {
	if code == "" {
		code = protocol.FileErrIO
	}
	if message == "" {
		message = "file transfer error"
	}
	writeJSON(w, fileErrorStatus(code), map[string]string{"error": message, "code": code})
}

func writeFileHubError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrAgentOffline):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "machine offline"})
	case errors.Is(err, ErrFileTimeout):
		writeFileError(w, protocol.FileErrIO, "agent did not answer in time")
	case errors.Is(err, context.Canceled):
		writeFileError(w, protocol.FileErrCancelled, "transfer canceled")
	default:
		writeFileError(w, protocol.FileErrIO, err.Error())
	}
}

func (s *Server) fileMachine(w http.ResponseWriter, r *http.Request) (Machine, bool) {
	id := r.PathValue("id")
	m, ok := s.Store.Machine(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return Machine{}, false
	}
	if !m.FileTransferAllowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "file transfer is disabled for this machine"})
		return Machine{}, false
	}
	if !s.Hub.IsOnline(id) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "machine offline"})
		return Machine{}, false
	}
	return m, true
}

func (s *Server) reserveFileTransfer(w http.ResponseWriter, r *http.Request, m Machine, transferID string) (context.Context, bool) {
	sess, _ := sessionFrom(r.Context())
	ctx, err := s.files.Reserve(r.Context(), transferID, m.ID, usernameFrom(r.Context()), sess.Role, sess.ExpiresAt)
	if err != nil {
		writeFileError(w, protocol.FileErrBusy, err.Error())
		return nil, false
	}
	current, ok := s.Store.Machine(m.ID)
	if !ok {
		s.files.Release(transferID)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return nil, false
	}
	if !current.FileTransferAllowed {
		s.files.Release(transferID)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "file transfer is disabled for this machine"})
		return nil, false
	}
	if sess.Role != RoleAdmin && s.Store.Maintenance() {
		s.files.Release(transferID)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "maintenance mode"})
		return nil, false
	}
	return ctx, true
}

func armFileDeadlines(ctx context.Context, w http.ResponseWriter) (rc *http.ResponseController, stop func()) {
	rc = http.NewResponseController(w)
	after := context.AfterFunc(ctx, func() {
		_ = rc.SetReadDeadline(time.Now())
		_ = rc.SetWriteDeadline(time.Now())
	})
	return rc, func() {
		after()
		_ = rc.SetReadDeadline(time.Time{})
		_ = rc.SetWriteDeadline(time.Time{})
	}
}

func (s *Server) cancelFileTransfer(machineID, transferID string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.Hub.SendWait(ctx, machineID, protocol.Marshal(protocol.TypeFileCancel, transferID, protocol.FileCancel{ID: transferID}))
}

func logFileTransfer(machineID, user, direction, path string, size int64, result string) {
	if result == "ok" {
		slog.Info("file transfer", "machine", machineID, "user", user, "direction", direction, "path", path, "size", size, "result", result)
		return
	}
	slog.Warn("file transfer", "machine", machineID, "user", user, "direction", direction, "path", path, "size", size, "result", result)
}

func fileLogPath(dir, name string) string {
	if strings.HasSuffix(dir, "/") || strings.HasSuffix(dir, "\\") {
		return dir + name
	}
	return dir + "/" + name
}

func waitFileEnvelope(ctx context.Context, ch <-chan protocol.Envelope, timeout time.Duration) (protocol.Envelope, error) {
	if timeout <= 0 {
		timeout = filePhaseTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case env, ok := <-ch:
		if !ok {
			return protocol.Envelope{}, ErrAgentOffline
		}
		return env, nil
	case <-ctx.Done():
		return protocol.Envelope{}, ctx.Err()
	case <-timer.C:
		return protocol.Envelope{}, ErrFileTimeout
	}
}

func (s *Server) handleFileList(w http.ResponseWriter, r *http.Request) {
	m, ok := s.fileMachine(w, r)
	if !ok {
		return
	}
	res, err := s.Hub.RequestFileList(r.Context(), m.ID, r.URL.Query().Get("path"), fileRequestTTL)
	if err != nil {
		writeFileHubError(w, err)
		return
	}
	if res.Code != "" || res.Error != "" {
		writeFileError(w, res.Code, res.Error)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleFileStat(w http.ResponseWriter, r *http.Request) {
	m, ok := s.fileMachine(w, r)
	if !ok {
		return
	}
	res, err := s.Hub.RequestFileStat(r.Context(), m.ID, r.URL.Query().Get("path"), fileRequestTTL)
	if err != nil {
		writeFileHubError(w, err)
		return
	}
	if res.Code != "" || res.Error != "" {
		writeFileError(w, res.Code, res.Error)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func decodeFileError(env protocol.Envelope) (protocol.FileError, bool) {
	if env.Type != protocol.TypeFileError {
		return protocol.FileError{}, false
	}
	var fe protocol.FileError
	if err := protocol.Into(env, &fe); err != nil {
		return protocol.FileError{}, false
	}
	return fe, true
}

func (s *Server) fileRootsMachine(w http.ResponseWriter, r *http.Request) (Machine, bool) {
	id := r.PathValue("id")
	m, ok := s.Store.Machine(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return Machine{}, false
	}
	if !s.Hub.IsOnline(id) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "machine offline"})
		return Machine{}, false
	}
	return m, true
}

func (s *Server) handleFileRootsGet(w http.ResponseWriter, r *http.Request) {
	m, ok := s.fileRootsMachine(w, r)
	if !ok {
		return
	}
	res, err := s.Hub.RequestFileRoots(r.Context(), m.ID, fileRequestTTL)
	if err != nil {
		writeFileHubError(w, err)
		return
	}
	if res.Code != "" || res.Error != "" {
		writeFileError(w, res.Code, res.Error)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleFileRootsSet(w http.ResponseWriter, r *http.Request) {
	m, ok := s.fileRootsMachine(w, r)
	if !ok {
		return
	}
	var req struct {
		Roots []string `json:"roots"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeFileError(w, protocol.FileErrInvalid, "invalid roots request")
		return
	}
	res, err := s.Hub.SetFileRoots(r.Context(), m.ID, req.Roots, fileRequestTTL)
	if err != nil {
		writeFileHubError(w, err)
		return
	}
	if res.Code != "" || res.Error != "" {
		writeFileError(w, res.Code, res.Error)
		return
	}
	slog.Info("file transfer roots changed", "machine", m.ID, "user", usernameFrom(r.Context()), "roots", res.Persisted)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	m, ok := s.fileMachine(w, r)
	if !ok {
		return
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		writeFileError(w, protocol.FileErrInvalid, "path required")
		return
	}
	transferID := newRequestID()
	ctx, ok := s.reserveFileTransfer(w, r, m, transferID)
	if !ok {
		return
	}
	defer s.files.Release(transferID)
	ch := s.Hub.RegisterFileChannel(transferID)
	defer s.Hub.UnregisterFileChannel(transferID)
	rc, stopDeadlines := armFileDeadlines(ctx, w)
	defer stopDeadlines()

	result := "error"
	logged := false
	completed := false
	var size int64
	user := usernameFrom(r.Context())
	defer func() {
		if !completed {
			s.cancelFileTransfer(m.ID, transferID)
			if result == "error" && ctx.Err() != nil {
				result = "cancelled"
			}
		}
		if !logged {
			logFileTransfer(m.ID, user, "download", path, size, result)
		}
	}()

	start := protocol.FileDownloadStart{ID: transferID, Path: path}
	if err := s.Hub.SendWait(ctx, m.ID, protocol.Marshal(protocol.TypeFileDownloadStart, transferID, start)); err != nil {
		writeFileHubError(w, err)
		return
	}
	env, err := waitFileEnvelope(ctx, ch, filePhaseTimeout)
	if err != nil {
		writeFileHubError(w, err)
		return
	}
	if fe, isErr := decodeFileError(env); isErr {
		writeFileError(w, fe.Code, fe.Message)
		return
	}
	if env.Type != protocol.TypeFileDownloadMeta {
		writeFileError(w, protocol.FileErrIO, "unexpected agent response")
		return
	}
	var meta protocol.FileDownloadMeta
	if err := protocol.Into(env, &meta); err != nil || meta.Size < 0 || meta.SHA256 == "" {
		writeFileError(w, protocol.FileErrIO, "invalid download metadata")
		return
	}
	size = meta.Size
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": meta.Name}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	} else {
		w.Header().Set("Content-Disposition", "attachment")
	}
	w.Header().Set("X-Roost-SHA256", meta.SHA256)
	_ = rc.SetWriteDeadline(time.Now().Add(fileChunkTimeout))
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}
	hasher := sha256.New()
	var written int64
	expectedSeq := uint64(1)
	for {
		env, err := waitFileEnvelope(ctx, ch, fileChunkTimeout)
		if err != nil {
			return
		}
		if fe, isErr := decodeFileError(env); isErr {
			slog.Warn("file download agent error", "machine", m.ID, "code", fe.Code, "err", fe.Message)
			return
		}
		if env.Type != protocol.TypeFileDownloadChunk {
			return
		}
		var chunk protocol.FileDownloadChunk
		if err := protocol.Into(env, &chunk); err != nil || chunk.ID != transferID || chunk.Seq != expectedSeq {
			return
		}
		expectedSeq++
		if written+int64(len(chunk.Data)) > meta.Size {
			return
		}
		if chunk.EOF {
			if written+int64(len(chunk.Data)) != meta.Size {
				return
			}
			_, _ = hasher.Write(chunk.Data)
			if !strings.EqualFold(hex.EncodeToString(hasher.Sum(nil)), meta.SHA256) {
				return
			}
			if len(chunk.Data) > 0 {
				_ = rc.SetWriteDeadline(time.Now().Add(fileChunkTimeout))
				if _, err := w.Write(chunk.Data); err != nil {
					return
				}
			}
			if flusher != nil {
				flusher.Flush()
			}
			result = "ok"
			logFileTransfer(m.ID, user, "download", path, size, result)
			logged = true
			completed = true
			ackCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = s.Hub.SendWait(ackCtx, m.ID, protocol.Marshal(protocol.TypeFileAck, transferID, protocol.FileAck{ID: transferID, Seq: chunk.Seq}))
			cancel()
			return
		}
		_, _ = hasher.Write(chunk.Data)
		written += int64(len(chunk.Data))
		if len(chunk.Data) > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(fileChunkTimeout))
			if _, err := w.Write(chunk.Data); err != nil {
				return
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
		if err := s.Hub.SendWait(ctx, m.ID, protocol.Marshal(protocol.TypeFileAck, transferID, protocol.FileAck{ID: transferID, Seq: chunk.Seq})); err != nil {
			return
		}
	}
}

func (s *Server) handleFileUpload(w http.ResponseWriter, r *http.Request) {
	m, ok := s.fileMachine(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	dir, name := q.Get("dir"), q.Get("name")
	if dir == "" || name == "" {
		writeFileError(w, protocol.FileErrInvalid, "dir and name required")
		return
	}
	overwrite := false
	if raw := q.Get("overwrite"); raw != "" {
		switch raw {
		case "true", "1":
			overwrite = true
		case "false", "0":
			overwrite = false
		default:
			writeFileError(w, protocol.FileErrInvalid, "invalid overwrite value")
			return
		}
	}
	transferID := newRequestID()
	ctx, ok := s.reserveFileTransfer(w, r, m, transferID)
	if !ok {
		return
	}
	defer s.files.Release(transferID)
	ch := s.Hub.RegisterFileChannel(transferID)
	defer s.Hub.UnregisterFileChannel(transferID)
	rc, stopDeadlines := armFileDeadlines(ctx, w)
	defer stopDeadlines()

	logPath := fileLogPath(dir, name)
	result := "error"
	logged := false
	completed := false
	var size int64
	user := usernameFrom(r.Context())
	defer func() {
		if !completed {
			s.cancelFileTransfer(m.ID, transferID)
			if result == "error" && ctx.Err() != nil {
				result = "cancelled"
			}
		}
		if !logged {
			logFileTransfer(m.ID, user, "upload", logPath, size, result)
		}
	}()

	start := protocol.FileUploadStart{ID: transferID, Dir: dir, Name: name, Size: r.ContentLength, Overwrite: overwrite}
	if err := s.Hub.SendWait(ctx, m.ID, protocol.Marshal(protocol.TypeFileUploadStart, transferID, start)); err != nil {
		writeFileHubError(w, err)
		return
	}
	env, err := waitFileEnvelope(ctx, ch, filePhaseTimeout)
	if err != nil {
		writeFileHubError(w, err)
		return
	}
	if fe, isErr := decodeFileError(env); isErr {
		writeFileError(w, fe.Code, fe.Message)
		return
	}
	if env.Type != protocol.TypeFileAck {
		writeFileError(w, protocol.FileErrIO, "unexpected agent response")
		return
	}
	var ready protocol.FileAck
	if err := protocol.Into(env, &ready); err != nil || ready.Seq != 0 {
		writeFileError(w, protocol.FileErrInvalid, "invalid upload ready response")
		return
	}

	hasher := sha256.New()
	buf := make([]byte, fileChunkSize)
	var total int64
	var seq uint64
	for {
		if err := ctx.Err(); err != nil {
			writeFileHubError(w, err)
			return
		}
		_ = rc.SetReadDeadline(time.Now().Add(fileChunkTimeout))
		n, readErr := r.Body.Read(buf)
		if n > 0 {
			seq++
			data := append([]byte(nil), buf[:n]...)
			_, _ = hasher.Write(data)
			total += int64(n)
			if err := s.Hub.SendWait(ctx, m.ID, protocol.Marshal(protocol.TypeFileUploadChunk, transferID, protocol.FileUploadChunk{ID: transferID, Seq: seq, Data: data})); err != nil {
				writeFileHubError(w, err)
				return
			}
			ackEnv, err := waitFileEnvelope(ctx, ch, fileChunkTimeout)
			if err != nil {
				writeFileHubError(w, err)
				return
			}
			if fe, isErr := decodeFileError(ackEnv); isErr {
				writeFileError(w, fe.Code, fe.Message)
				return
			}
			var ack protocol.FileAck
			if ackEnv.Type != protocol.TypeFileAck || protocol.Into(ackEnv, &ack) != nil || ack.ID != transferID || ack.Seq != seq {
				writeFileError(w, protocol.FileErrInvalid, "invalid upload ack")
				return
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if ctx.Err() != nil {
				writeFileHubError(w, ctx.Err())
				return
			}
			writeFileError(w, protocol.FileErrInvalid, "upload body read failed: "+readErr.Error())
			return
		}
	}
	if err := s.Hub.SendWait(ctx, m.ID, protocol.Marshal(protocol.TypeFileUploadDone, transferID, protocol.FileUploadDone{ID: transferID, Size: total})); err != nil {
		writeFileHubError(w, err)
		return
	}
	env, err = waitFileEnvelope(ctx, ch, filePhaseTimeout)
	if err != nil {
		writeFileHubError(w, err)
		return
	}
	if fe, isErr := decodeFileError(env); isErr {
		writeFileError(w, fe.Code, fe.Message)
		return
	}
	if env.Type != protocol.TypeFileUploadStaged {
		writeFileError(w, protocol.FileErrIO, "unexpected agent response")
		return
	}
	var staged protocol.FileUploadStaged
	if err := protocol.Into(env, &staged); err != nil {
		writeFileError(w, protocol.FileErrIO, "invalid upload staged response")
		return
	}
	serverSum := hex.EncodeToString(hasher.Sum(nil))
	if staged.ID != transferID || staged.Size != total || !strings.EqualFold(staged.SHA256, serverSum) {
		writeFileError(w, protocol.FileErrIO, "checksum mismatch")
		return
	}
	if err := s.Hub.SendWait(ctx, m.ID, protocol.Marshal(protocol.TypeFileCommit, transferID, protocol.FileCommit{ID: transferID})); err != nil {
		writeFileHubError(w, err)
		return
	}
	env, err = waitFileEnvelope(ctx, ch, filePhaseTimeout)
	if err != nil {
		writeFileHubError(w, err)
		return
	}
	if fe, isErr := decodeFileError(env); isErr {
		writeFileError(w, fe.Code, fe.Message)
		return
	}
	if env.Type != protocol.TypeFileDone {
		writeFileError(w, protocol.FileErrIO, "unexpected agent response")
		return
	}
	var done protocol.FileDone
	if err := protocol.Into(env, &done); err != nil || done.ID != transferID || done.Size != total || !strings.EqualFold(done.SHA256, serverSum) {
		writeFileError(w, protocol.FileErrIO, "invalid commit response")
		return
	}
	size = total
	result = "ok"
	logFileTransfer(m.ID, user, "upload", logPath, size, result)
	logged = true
	completed = true
	writeJSON(w, http.StatusOK, map[string]any{"path": done.Path, "size": done.Size, "sha256": done.SHA256})
}
