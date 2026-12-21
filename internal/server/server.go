package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/roost/internal/protocol"
	"github.com/guionardo/roost/web"
)

// Version is stamped at build time by main.
var Version = "dev"

var agentAssets = map[string]string{
	"linux/amd64":   "roost-agent_linux_amd64",
	"linux/armv7":   "roost-agent_linux_armv7",
	"darwin/arm64":  "roost-agent_darwin_arm64",
	"darwin/amd64":  "roost-agent_darwin_amd64",
	"windows/amd64": "roost-agent_windows_amd64.exe",
	"windows/idle":  "roost-agent_windows_idle.exe",
}

type Server struct {
	Store        *Store
	Hub          *Hub
	Auth         *Auth
	AgentsDir    string
	MetricsToken string
	startedAt    time.Time
	liveMu       sync.Mutex
	liveSubs     map[chan struct{}]struct{}
	conns        *connRegistry
	files        *fileRegistry
	mux          *http.ServeMux
	upgrader     websocket.Upgrader
}

func New(store *Store) *Server {
	s := &Server{
		Store:     store,
		Hub:       NewHub(120),
		Auth:      NewAuth(store),
		AgentsDir: "agents",
		startedAt: time.Now(),
		liveSubs:  map[chan struct{}]struct{}{},
		conns:     newConnRegistry(),
		files:     newFileRegistry(),
		mux:       http.NewServeMux(),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
		},
	}
	s.upgrader.CheckOrigin = s.allowedOrigin
	s.Hub.SetOnChange(s.broadcastLive)
	s.Hub.SetOnAgentReset(func(machineID string) { s.files.CancelMachine(machineID) })
	s.routes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	securityHeaders(s.originGuard(s.mux)).ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("POST /api/login", s.Auth.Login)
	s.mux.HandleFunc("POST /api/logout", s.Auth.Logout)
	s.mux.HandleFunc("GET /api/auth/config", s.Auth.AuthConfig)
	s.mux.HandleFunc("GET /auth/login", s.Auth.OIDCLogin)
	s.mux.HandleFunc("GET /auth/callback", s.Auth.OIDCCallback)
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /download/agent/{os}/{arch}", s.handleAgentDownload)
	s.mux.HandleFunc("GET /download/agent/beta/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		s.serveDownload(w, r, "beta/manifest.json", "application/json")
	})
	s.mux.HandleFunc("GET /download/agent/beta/{os}/{arch}", s.handleBetaAgentDownload)
	s.mux.HandleFunc("GET /download/install-agent.sh", func(w http.ResponseWriter, r *http.Request) {
		s.serveDownload(w, r, "install-agent.sh", "text/plain; charset=utf-8")
	})
	s.mux.HandleFunc("GET /download/install-agent.ps1", func(w http.ResponseWriter, r *http.Request) {
		s.serveDownload(w, r, "install-agent.ps1", "text/plain; charset=utf-8")
	})
	s.mux.HandleFunc("GET /download/agent/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		s.serveDownload(w, r, "manifest.json", "application/json")
	})
	s.mux.HandleFunc("GET /download/agent-idle/windows/amd64", s.handleAgentIdleDownload)
	read := s.Auth.RequireRole(RoleViewer, RoleOperator, RoleAdmin)
	operate := s.Auth.RequireRole(RoleOperator, RoleAdmin)
	admin := s.Auth.RequireRole(RoleAdmin)
	s.mux.Handle("GET /api/me", read(http.HandlerFunc(s.Auth.Me)))
	s.mux.Handle("GET /api/server", read(http.HandlerFunc(s.handleServerStats)))
	s.mux.Handle("GET /api/ws", read(http.HandlerFunc(s.handleLiveWS)))
	s.mux.Handle("POST /api/password", admin(http.HandlerFunc(s.Auth.ChangePassword)))
	s.mux.Handle("POST /api/maintenance", admin(http.HandlerFunc(s.handleMaintenance)))
	s.mux.Handle("GET /api/machines", read(http.HandlerFunc(s.handleMachines)))
	s.mux.Handle("POST /api/machines", operate(http.HandlerFunc(s.handleMachines)))
	s.mux.Handle("DELETE /api/machines/{id}", operate(http.HandlerFunc(s.handleMachineDelete)))
	s.mux.Handle("GET /api/machines/{id}", read(http.HandlerFunc(s.handleMachineGet)))
	s.mux.Handle("PATCH /api/machines/{id}", operate(http.HandlerFunc(s.handleMachinePatch)))
	s.mux.Handle("PUT /api/machines/{id}/server-url", operate(http.HandlerFunc(s.handleSetServerURL)))
	s.mux.Handle("GET /api/machines/{id}/processes", read(http.HandlerFunc(s.handleProcesses)))
	s.mux.Handle("GET /api/machines/{id}/logs", read(http.HandlerFunc(s.handleLogs)))
	s.mux.Handle("POST /api/machines/{id}/token", operate(http.HandlerFunc(s.handleRegenerateToken)))
	s.mux.Handle("POST /api/machines/{id}/update", operate(http.HandlerFunc(s.handleMachineUpdate)))
	s.mux.Handle("POST /api/agents/update", operate(http.HandlerFunc(s.handleAgentsUpdate)))
	s.mux.Handle("GET /api/machines/{id}/terminal", operate(http.HandlerFunc(s.handleTerminal)))
	s.mux.Handle("POST /api/machines/{id}/terminal/close", operate(http.HandlerFunc(s.handleTerminalClose)))
	s.mux.Handle("GET /api/machines/{id}/files", operate(http.HandlerFunc(s.handleFileList)))
	s.mux.Handle("GET /api/machines/{id}/files/stat", operate(http.HandlerFunc(s.handleFileStat)))
	s.mux.Handle("GET /api/machines/{id}/files/download", operate(http.HandlerFunc(s.handleFileDownload)))
	s.mux.Handle("PUT /api/machines/{id}/files/upload", operate(http.HandlerFunc(s.handleFileUpload)))
	s.mux.Handle("GET /api/machines/{id}/files/roots", operate(http.HandlerFunc(s.handleFileRootsGet)))
	s.mux.Handle("PUT /api/machines/{id}/files/roots", operate(http.HandlerFunc(s.handleFileRootsSet)))
	s.mux.HandleFunc("GET /agent/ws", s.handleAgentWS)
	s.mux.HandleFunc("GET /agent/probe", s.handleAgentProbe)

	static, err := fs.Sub(web.FS, "static")
	if err != nil {
		panic(err)
	}
	indexHTML, err := fs.ReadFile(static, "index.html")
	if err != nil {
		panic(err)
	}
	version := url.QueryEscape(Version)
	indexPage := strings.NewReplacer(
		`/styles.css`, `/styles.css?v=`+version,
		`/vendor/xterm.css`, `/vendor/xterm.css?v=`+version,
		`/vendor/xterm.js`, `/vendor/xterm.js?v=`+version,
		`/vendor/addon-fit.js`, `/vendor/addon-fit.js?v=`+version,
		`/app.js`, `/app.js?v=`+version,
	).Replace(string(indexHTML))
	s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(indexPage))
	})
	s.mux.Handle("GET /", http.FileServerFS(static))
}

func (s *Server) handleMaintenance(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	enabled := *req.Enabled
	if err := s.Store.SetMaintenance(enabled); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update failed"})
		return
	}
	if enabled {
		s.conns.CloseNonAdmin()
		s.Hub.TerminateNonAdminTerminals()
		s.files.CancelNonAdmin()
	}
	slog.Info("maintenance mode changed", "enabled", enabled, "by", usernameFrom(r.Context()))
	writeJSON(w, http.StatusOK, map[string]bool{"maintenance": enabled})
}

func (s *Server) trackConn(sess Session, conn *websocket.Conn) func() {
	return s.conns.Add(sess.Username, sess.Role, sess.ExpiresAt, func() { _ = conn.Close() })
}

func (s *Server) handleMachines(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name required"})
			return
		}
		m, token, err := s.Store.AddMachine(strings.TrimSpace(req.Name))
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create failed"})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"machine": m, "token": token})
		return
	}

	stored := s.Store.Machines()
	views := make([]protocol.MachineView, 0, len(stored))
	for _, m := range stored {
		views = append(views, s.machineView(m))
	}
	writeJSON(w, http.StatusOK, views)
}

func (s *Server) machineView(m Machine) protocol.MachineView {
	latest := s.manifestVersion()
	busy, sessionID := s.Hub.TerminalStatus(m.ID)
	v := protocol.MachineView{
		ID:                  m.ID,
		Name:                m.Name,
		Hostname:            m.Hostname,
		OS:                  m.OS,
		Arch:                m.Arch,
		Version:             m.Version,
		TerminalAllowed:     m.TerminalAllowed,
		TerminalBusy:        busy,
		TerminalSessionID:   sessionID,
		FileTransferAllowed: m.FileTransferAllowed,
		ServerURL:           m.ServerURL,
		LastSeen:            m.LastSeen,
		LatestVersion:       latest,
		UpdateAvailable:     m.Version != "" && latest != "" && m.Version != latest,
	}
	if m.Update != nil {
		copy := *m.Update
		v.Update = &copy
	}
	if st, ok := s.Hub.Get(m.ID); ok {
		v.Online = st.Online
		if !st.LastSeen.IsZero() {
			v.LastSeen = st.LastSeen.Unix()
		}
		if st.Online && st.HasMetrics {
			mm := st.Metrics
			v.Metrics = &mm
		}
	}
	return v
}

func (s *Server) handleMachineGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	for _, m := range s.Store.Machines() {
		if m.ID != id {
			continue
		}
		var ring []protocol.Metrics
		if st, ok := s.Hub.Get(id); ok && st.Online {
			ring = st.Ring
		}
		writeJSON(w, http.StatusOK, struct {
			protocol.MachineView
			Ring []protocol.Metrics `json:"ring,omitempty"`
		}{s.machineView(m), ring})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
}

func (s *Server) handleMachinePatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		TerminalAllowed     *bool `json:"terminal_allowed"`
		FileTransferAllowed *bool `json:"file_transfer_allowed"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if req.TerminalAllowed == nil && req.FileTransferAllowed == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "terminal_allowed or file_transfer_allowed required"})
		return
	}
	if req.TerminalAllowed != nil {
		ok, err := s.Store.SetTerminalAllowed(id, *req.TerminalAllowed)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update failed"})
			return
		}
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
	}
	if req.FileTransferAllowed != nil {
		ok, err := s.Store.SetFileTransferAllowed(id, *req.FileTransferAllowed)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update failed"})
			return
		}
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		if !*req.FileTransferAllowed {
			s.files.CancelMachine(id)
		}
	}
	m, _ := s.Store.Machine(id)
	writeJSON(w, http.StatusOK, s.machineView(m))
}

func (s *Server) handleProcesses(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	found := false
	for _, m := range s.Store.Machines() {
		if m.ID == id {
			found = true
			break
		}
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	req := protocol.ProcessRequest{
		Offset: queryInt(r.URL.Query().Get("offset"), 0),
		Limit:  queryInt(r.URL.Query().Get("limit"), 100),
	}
	if req.Limit <= 0 || req.Limit > 200 {
		req.Limit = 100
	}
	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		if len(q) > 100 {
			q = q[:100]
		}
		req.Query = q
	}
	procs, err := s.Hub.RequestProcesses(ctx, id, req, 5*time.Second)
	if err != nil {
		switch {
		case errors.Is(err, ErrAgentOffline):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "machine offline"})
		case errors.Is(err, ErrProcessTimeout), errors.Is(err, context.DeadlineExceeded):
			writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "agent timeout"})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "process request failed"})
		}
		return
	}
	if procs == nil {
		procs = []protocol.Process{}
	}
	writeJSON(w, http.StatusOK, procs)
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.Store.Machine(id); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	maxBytes := queryInt(r.URL.Query().Get("max_bytes"), 64<<10)
	if maxBytes <= 0 || maxBytes > 256<<10 {
		maxBytes = 64 << 10
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	chunk, err := s.Hub.RequestLogs(ctx, id, protocol.LogRequest{MaxBytes: maxBytes}, 5*time.Second)
	if err != nil {
		switch {
		case errors.Is(err, ErrAgentOffline):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "machine offline"})
		case errors.Is(err, ErrLogTimeout), errors.Is(err, context.DeadlineExceeded):
			writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "agent timeout"})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "log request failed"})
		}
		return
	}
	if chunk.Error != "" {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": chunk.Error})
		return
	}
	writeJSON(w, http.StatusOK, chunk)
}

// handleTerminal bridges one browser WebSocket to one agent PTY session.
func (s *Server) handleTerminal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, ok := s.Store.Machine(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	if !m.TerminalAllowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "terminal is disabled for this machine"})
		return
	}
	if !s.Hub.IsOnline(id) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "machine offline"})
		return
	}

	query := r.URL.Query()
	resumeToken := query.Get("token")
	offset := queryInt64(query.Get("offset"), 0)
	cols := queryUint16(query.Get("cols"), 80)
	rows := queryUint16(query.Get("rows"), 24)
	sess, _ := sessionFrom(r.Context())
	initial := resumeToken == ""
	var sessionID, token string
	if initial {
		sessionID = newRequestID()
		term, err := s.Hub.StartTerminal(id, sessionID, terminalOwner{role: sess.Role, expires: sess.ExpiresAt})
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "terminal already open"})
			return
		}
		token = term.token
	} else {
		sid, err := s.Hub.LookupTerminal(id, resumeToken)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "terminal session not found"})
			return
		}
		sessionID = sid
		token = resumeToken
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		if initial {
			s.Hub.EndTerminal(sessionID)
		}
		return
	}
	defer func() { _ = conn.Close() }()
	conn.SetReadLimit(1 << 20)
	remove := s.trackConn(sess, conn)
	defer remove()
	if s.terminalShouldTerminate(sess) {
		if initial {
			s.Hub.EndTerminal(sessionID)
		} else {
			s.Hub.TerminateTerminal(sessionID)
		}
		return
	}

	attachOffset := offset
	if initial {
		attachOffset = 0
	}
	att, replay, err := s.Hub.AttachTerminal(sessionID, attachOffset)
	if err != nil {
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = conn.WriteMessage(websocket.TextMessage, protocol.Marshal(protocol.TypeTermExit, sessionID, protocol.TermExit{
			SessionID: sessionID,
			Code:      -1,
			Error:     "terminal session ended",
		}))
		if initial {
			s.Hub.EndTerminal(sessionID)
		}
		return
	}

	writeFailed := false
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, protocol.Marshal(protocol.TypeTermReady, sessionID, protocol.TermReady{
		SessionID:    sessionID,
		ResumeToken:  token,
		GraceSeconds: int(terminalResumeGrace / time.Second),
	})); err != nil {
		writeFailed = true
	}
	for _, td := range replay {
		if writeFailed {
			break
		}
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := conn.WriteMessage(websocket.TextMessage, protocol.Marshal(protocol.TypeTermData, sessionID, td)); err != nil {
			writeFailed = true
		}
	}
	if writeFailed {
		if initial {
			s.Hub.EndTerminal(sessionID)
		} else {
			s.Hub.DetachTerminal(sessionID, att)
		}
		return
	}
	if initial {
		if !s.Hub.Send(id, protocol.Marshal(protocol.TypeTermOpen, sessionID, protocol.TermOpen{SessionID: sessionID, Cols: cols, Rows: rows})) {
			s.Hub.EndTerminal(sessionID)
			return
		}
	}

	disconnect := make(chan bool, 1)
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				disconnect <- s.terminalShouldTerminate(sess)
				return
			}
			env, err := protocol.Decode(data)
			if err != nil {
				continue
			}
			switch env.Type {
			case protocol.TypeTermData:
				var td protocol.TermData
				if protocol.Into(env, &td) == nil {
					td.SessionID = sessionID
					s.Hub.Send(id, protocol.Marshal(protocol.TypeTermData, sessionID, td))
				}
			case protocol.TypeTermResize:
				var tr protocol.TermResize
				if protocol.Into(env, &tr) == nil {
					tr.SessionID = sessionID
					s.Hub.Send(id, protocol.Marshal(protocol.TypeTermResize, sessionID, tr))
				}
			case protocol.TypeTermClose:
				disconnect <- true
				return
			}
		}
	}()

	detachOrTerminate := func() {
		if s.terminalShouldTerminate(sess) {
			s.Hub.TerminateTerminal(sessionID)
		} else {
			s.Hub.DetachTerminal(sessionID, att)
		}
	}
	for {
		select {
		case terminate := <-disconnect:
			if terminate {
				s.Hub.TerminateTerminal(sessionID)
			} else {
				s.Hub.DetachTerminal(sessionID, att)
			}
			return
		case <-att.done:
			if att.wasResumed() {
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4001, "session resumed"), time.Now().Add(time.Second))
			}
			return
		case td := <-att.data:
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteMessage(websocket.TextMessage, protocol.Marshal(protocol.TypeTermData, sessionID, td)); err != nil {
				detachOrTerminate()
				return
			}
		case te := <-att.exit:
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			_ = conn.WriteMessage(websocket.TextMessage, protocol.Marshal(protocol.TypeTermExit, sessionID, te))
			return
		}
	}
}

func (s *Server) terminalShouldTerminate(sess Session) bool {
	if !sess.ExpiresAt.IsZero() && !time.Now().Before(sess.ExpiresAt) {
		return true
	}
	return sess.Role != RoleAdmin && s.Store.Maintenance()
}

func (s *Server) handleTerminalClose(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.Store.Machine(id); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if req.Token != "" {
		if sid, err := s.Hub.LookupTerminal(id, req.Token); err == nil {
			s.Hub.TerminateTerminal(sid)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func queryInt64(value string, fallback int64) int64 {
	if value == "" {
		return fallback
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

func queryUint16(value string, fallback uint16) uint16 {
	if value == "" {
		return fallback
	}
	n, err := strconv.ParseUint(value, 10, 16)
	if err != nil || n == 0 {
		return fallback
	}
	return uint16(n)
}

func queryInt(value string, fallback int) int {
	if value == "" {
		return fallback
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

func (s *Server) handleMachineDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ok, err := s.Store.RemoveMachine(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete failed"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	s.Hub.Disconnect(id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRegenerateToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	token, ok, err := s.Store.RegenerateToken(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "regenerate failed"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	s.Hub.Disconnect(id)
	writeJSON(w, http.StatusOK, map[string]string{"token": token})
}

func (s *Server) handleMachineUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, ok := s.Store.Machine(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	status, err := s.Hub.RequestUpdate(r.Context(), id, 5*time.Second)
	if err != nil {
		if errors.Is(err, ErrAgentOffline) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "machine offline"})
			return
		}
		// Older agents check the manifest but do not send update_status.
		latest := s.manifestVersion()
		if latest != "" && m.Version == latest {
			writeJSON(w, http.StatusOK, map[string]string{"status": "up_to_date", "version": latest})
			return
		}
		if s.Hub.TriggerUpdate(id) {
			writeJSON(w, http.StatusAccepted, map[string]string{"status": "requested", "version": latest})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": "machine offline"})
		return
	}
	switch status.Status {
	case "up_to_date":
		writeJSON(w, http.StatusOK, status)
	case "updating":
		writeJSON(w, http.StatusAccepted, status)
	case "failed":
		writeJSON(w, http.StatusBadGateway, status)
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid update status"})
	}
}

func (s *Server) handleAgentsUpdate(w http.ResponseWriter, r *http.Request) {
	latest := s.manifestVersion()
	requested, upToDate := 0, 0
	for _, m := range s.Store.Machines() {
		if latest != "" && m.Version == latest {
			upToDate++
			continue
		}
		if s.Hub.TriggerUpdate(m.ID) {
			requested++
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"requested":  requested,
		"up_to_date": upToDate,
		"version":    latest,
	})
}

func (s *Server) manifestVersion() string {
	b, err := os.ReadFile(filepath.Join(s.AgentsDir, "manifest.json"))
	if err != nil {
		return ""
	}
	var manifest protocol.AgentManifest
	if json.Unmarshal(b, &manifest) != nil {
		return ""
	}
	return manifest.Version
}

func (s *Server) handleAgentDownload(w http.ResponseWriter, r *http.Request) {
	name, ok := agentAssets[r.PathValue("os")+"/"+r.PathValue("arch")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.serveDownload(w, r, name, "application/octet-stream")
}

func (s *Server) handleAgentIdleDownload(w http.ResponseWriter, r *http.Request) {
	s.serveDownload(w, r, "roost-agent_windows_idle.exe", "application/octet-stream")
}

func (s *Server) handleBetaAgentDownload(w http.ResponseWriter, r *http.Request) {
	name, ok := agentAssets[r.PathValue("os")+"/"+r.PathValue("arch")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.serveDownload(w, r, "beta/"+name, "application/octet-stream")
}

func (s *Server) serveDownload(w http.ResponseWriter, r *http.Request, name, contentType string) {
	path := filepath.Join(s.AgentsDir, name)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(name)+`"`)
	http.ServeFile(w, r, path)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": Version})
}

func (s *Server) handleServerStats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.selfStats())
}

func (s *Server) broadcastLive() {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	for sub := range s.liveSubs {
		select {
		case sub <- struct{}{}:
		default:
		}
	}
}

// handleLiveWS pushes a small refresh signal whenever live machine state
// changes. The dashboard still reads data through the authenticated JSON API.
func (s *Server) handleLiveWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	conn.SetReadLimit(1 << 10)
	sess, _ := sessionFrom(r.Context())
	remove := s.trackConn(sess, conn)
	defer remove()
	if s.Store.Maintenance() && sess.Role != RoleAdmin {
		return
	}

	sub := make(chan struct{}, 1)
	s.liveMu.Lock()
	s.liveSubs[sub] = struct{}{}
	s.liveMu.Unlock()
	defer func() {
		s.liveMu.Lock()
		delete(s.liveSubs, sub)
		close(sub)
		s.liveMu.Unlock()
	}()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	write := func() bool {
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"refresh"}`)) == nil
	}
	if !write() {
		return
	}

	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-done:
			return
		case <-ping.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				return
			}
		case <-sub:
			if !write() {
				return
			}
		}
	}
}

func (s *Server) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r)
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	m, ok := s.Store.MachineByToken(token)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ac := s.Hub.Register(m.ID, conn)
	s.Hub.Send(m.ID, protocol.Marshal(protocol.TypeAck, "", struct{}{}))
	go s.agentWriter(ac)
	s.agentReader(ac)
}

// Agent outbound connection auth has no user cookies; the token in the
// Authorization header selects the machine. The probe endpoint lets an agent
// validate a candidate server URL and token without registering a second
// websocket connection.
func (s *Server) handleAgentProbe(w http.ResponseWriter, r *http.Request) {
	// Responses depend on the bearer token; never let a proxy cache them across tokens.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Authorization")
	if _, ok := s.Store.MachineByToken(bearerToken(r)); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if after, ok := strings.CutPrefix(h, "Bearer "); ok {
		return strings.TrimSpace(after)
	}
	return ""
}

func bearerMatches(r *http.Request, want string) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(token), []byte(want)) == 1
}

func (s *Server) agentWriter(ac *agentConn) {
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ac.done:
			return
		case msg := <-ac.send:
			_ = ac.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := ac.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				ac.Close()
				return
			}
		case <-ping.C:
			_ = ac.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := ac.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				ac.Close()
				return
			}
		}
	}
}

func (s *Server) agentReader(ac *agentConn) {
	defer s.Hub.Unregister(ac.MachineID, ac)
	for {
		mt, data, err := ac.conn.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.TextMessage {
			continue
		}
		env, err := protocol.Decode(data)
		if err != nil {
			continue
		}
		switch env.Type {
		case protocol.TypeRegister:
			var reg protocol.Register
			if protocol.Into(env, &reg) == nil {
				reg.MachineID = ac.MachineID
				s.Store.UpdateAgent(ac.MachineID, reg)
				s.Hub.Touch(ac.MachineID)
			}
		case protocol.TypeHeartbeat:
			s.Store.Touch(ac.MachineID)
			s.Hub.Touch(ac.MachineID)
		case protocol.TypeMetrics:
			var metrics protocol.Metrics
			if protocol.Into(env, &metrics) == nil {
				s.Hub.UpdateMetrics(ac.MachineID, metrics)
				s.Store.Touch(ac.MachineID)
			}
		case protocol.TypeProcesses:
			var procs []protocol.Process
			if protocol.Into(env, &procs) == nil {
				s.Hub.deliverProcesses(env.ID, procs)
			}
		case protocol.TypeUpdateStatus:
			var status protocol.UpdateStatus
			if protocol.Into(env, &status) == nil {
				s.Hub.deliverUpdateStatus(env.ID, status)
				rec := protocol.UpdateRecord{
					Status:  status.Status,
					Current: status.Current,
					Target:  status.Target,
					Error:   status.Error,
					At:      time.Now().Unix(),
				}
				if err := s.Store.SetUpdateStatus(ac.MachineID, rec); err != nil {
					slog.Warn("save update status", "machine", ac.MachineID, "err", err)
				}
				s.Hub.Touch(ac.MachineID)
			}
		case protocol.TypeLogs:
			var chunk protocol.LogChunk
			if protocol.Into(env, &chunk) == nil {
				s.Hub.deliverLogs(env.ID, chunk)
			}
		case protocol.TypeTermData:
			var td protocol.TermData
			if protocol.Into(env, &td) == nil {
				s.Hub.deliverTermData(env.ID, td)
			}
		case protocol.TypeTermExit:
			var te protocol.TermExit
			if protocol.Into(env, &te) == nil {
				s.Hub.deliverTermExit(env.ID, te)
			}
		case protocol.TypeFileListResult, protocol.TypeFileStatResult, protocol.TypeFileDownloadMeta, protocol.TypeFileDownloadChunk, protocol.TypeFileAck, protocol.TypeFileUploadStaged, protocol.TypeFileDone, protocol.TypeFileError, protocol.TypeFileRootsResult, protocol.TypeServerURLResult:
			s.Hub.deliverFileEnvelope(env)
		}
	}
}

// MetricsHandler renders current gauges in Prometheus text format for the OTEL
// collector's prometheus receiver (ADR-0004).
func (s *Server) MetricsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.MetricsToken != "" && !bearerMatches(r, s.MetricsToken) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="roost"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		stats := s.selfStats()
		fmt.Fprintln(w, "# HELP roost_server_uptime_seconds Server process uptime.")
		fmt.Fprintln(w, "# TYPE roost_server_uptime_seconds gauge")
		fmt.Fprintln(w, "# HELP roost_server_goroutines Current goroutine count.")
		fmt.Fprintln(w, "# TYPE roost_server_goroutines gauge")
		fmt.Fprintln(w, "# HELP roost_server_rss_bytes Resident set size (VmRSS on Linux).")
		fmt.Fprintln(w, "# TYPE roost_server_rss_bytes gauge")
		fmt.Fprintln(w, "# HELP roost_server_heap_alloc_bytes Allocated Go heap bytes.")
		fmt.Fprintln(w, "# TYPE roost_server_heap_alloc_bytes gauge")
		fmt.Fprintln(w, "# HELP roost_server_heap_sys_bytes Go heap bytes obtained from the OS.")
		fmt.Fprintln(w, "# TYPE roost_server_heap_sys_bytes gauge")
		fmt.Fprintln(w, "# HELP roost_server_gc_count Completed garbage collections.")
		fmt.Fprintln(w, "# TYPE roost_server_gc_count counter")
		fmt.Fprintln(w, "# HELP roost_server_gc_pause_seconds_total Total GC pause time.")
		fmt.Fprintln(w, "# TYPE roost_server_gc_pause_seconds_total counter")
		fmt.Fprintf(w, "roost_server_uptime_seconds %d\n", stats.UptimeSeconds)
		fmt.Fprintf(w, "roost_server_goroutines %d\n", stats.Goroutines)
		fmt.Fprintf(w, "roost_server_rss_bytes %d\n", stats.RSSBytes)
		fmt.Fprintf(w, "roost_server_heap_alloc_bytes %d\n", stats.HeapAllocBytes)
		fmt.Fprintf(w, "roost_server_heap_sys_bytes %d\n", stats.HeapSysBytes)
		fmt.Fprintf(w, "roost_server_gc_count %d\n", stats.GCCount)
		fmt.Fprintf(w, "roost_server_gc_pause_seconds_total %g\n", stats.GCPauseSeconds)
		fmt.Fprintln(w, "# HELP roost_up Whether the agent is connected.")
		fmt.Fprintln(w, "# TYPE roost_up gauge")
		fmt.Fprintln(w, "# HELP roost_last_seen_seconds Unix time of the last heartbeat.")
		fmt.Fprintln(w, "# TYPE roost_last_seen_seconds gauge")
		fmt.Fprintln(w, "# TYPE roost_cpu_percent gauge")
		fmt.Fprintln(w, "# TYPE roost_mem_used_bytes gauge")
		fmt.Fprintln(w, "# TYPE roost_mem_total_bytes gauge")
		fmt.Fprintln(w, "# HELP roost_disk_used_bytes Used bytes per mounted filesystem.")
		fmt.Fprintln(w, "# TYPE roost_disk_used_bytes gauge")
		fmt.Fprintln(w, "# HELP roost_disk_total_bytes Total bytes per mounted filesystem.")
		fmt.Fprintln(w, "# TYPE roost_disk_total_bytes gauge")
		fmt.Fprintln(w, "# HELP roost_disk_free_bytes Free bytes per mounted filesystem.")
		fmt.Fprintln(w, "# TYPE roost_disk_free_bytes gauge")
		fmt.Fprintln(w, "# TYPE roost_uptime_seconds gauge")
		fmt.Fprintln(w, "# TYPE roost_agent_uptime_seconds gauge")
		fmt.Fprintln(w, "# HELP roost_idle_seconds Seconds since last user input (best effort; absent when unknown).")
		fmt.Fprintln(w, "# TYPE roost_idle_seconds gauge")
		fmt.Fprintln(w, "# HELP roost_foreground_info Foreground application/process name (best effort; never window titles).")
		fmt.Fprintln(w, "# TYPE roost_foreground_info gauge")
		fmt.Fprintln(w, "# HELP roost_smart_available Whether SMART polling reported ok (1) or missing tool/permission/error (0).")
		fmt.Fprintln(w, "# TYPE roost_smart_available gauge")
		fmt.Fprintln(w, "# HELP roost_smart_health Drive overall SMART health (1 passed, 0 failed; unknown omitted).")
		fmt.Fprintln(w, "# TYPE roost_smart_health gauge")
		fmt.Fprintln(w, "# HELP roost_smart_temperature_celsius Drive temperature in degrees Celsius.")
		fmt.Fprintln(w, "# TYPE roost_smart_temperature_celsius gauge")
		fmt.Fprintln(w, "# HELP roost_smart_wear_percent Drive wear percentage (0 new, 100 worn).")
		fmt.Fprintln(w, "# TYPE roost_smart_wear_percent gauge")
		fmt.Fprintln(w, "# HELP roost_smart_reallocated_sectors ATA reallocated sector count.")
		fmt.Fprintln(w, "# TYPE roost_smart_reallocated_sectors gauge")

		for _, m := range s.Store.Machines() {
			labels := fmt.Sprintf(`machine=%q,name=%q,hostname=%q,os=%q`, m.ID, m.Name, m.Hostname, m.OS)
			st, ok := s.Hub.Get(m.ID)
			up, last := 0, m.LastSeen
			if ok && st.Online {
				up = 1
			}
			if ok && !st.LastSeen.IsZero() {
				last = st.LastSeen.Unix()
			}
			fmt.Fprintf(w, "roost_up{%s} %d\n", labels, up)
			fmt.Fprintf(w, "roost_last_seen_seconds{%s} %d\n", labels, last)
			if !ok || !st.Online || !st.HasMetrics {
				continue
			}
			mm := st.Metrics
			fmt.Fprintf(w, "roost_cpu_percent{%s} %g\n", labels, mm.CPU)
			fmt.Fprintf(w, "roost_mem_used_bytes{%s} %d\n", labels, mm.MemUsed)
			fmt.Fprintf(w, "roost_mem_total_bytes{%s} %d\n", labels, mm.MemTotal)
			if len(mm.Disks) > 0 {
				for _, d := range mm.Disks {
					diskLabels := fmt.Sprintf("%s,device=%q,mountpoint=%q,fstype=%q", labels, d.Device, d.Mount, d.FSType)
					fmt.Fprintf(w, "roost_disk_used_bytes{%s} %d\n", diskLabels, d.Used)
					fmt.Fprintf(w, "roost_disk_total_bytes{%s} %d\n", diskLabels, d.Total)
					fmt.Fprintf(w, "roost_disk_free_bytes{%s} %d\n", diskLabels, d.Free)
				}
			} else {
				fmt.Fprintf(w, "roost_disk_used_bytes{%s} %d\n", labels, mm.DiskUsed)
				fmt.Fprintf(w, "roost_disk_total_bytes{%s} %d\n", labels, mm.DiskTotal)
				if mm.DiskTotal >= mm.DiskUsed {
					fmt.Fprintf(w, "roost_disk_free_bytes{%s} %d\n", labels, mm.DiskTotal-mm.DiskUsed)
				}
			}
			fmt.Fprintf(w, "roost_uptime_seconds{%s} %d\n", labels, mm.UptimeSeconds)
			fmt.Fprintf(w, "roost_agent_uptime_seconds{%s} %d\n", labels, mm.AgentUptimeSeconds)
			if st.Online && mm.IdleSeconds >= 0 {
				fmt.Fprintf(w, "roost_idle_seconds{%s} %g\n", labels, mm.IdleSeconds)
			}
			if st.Online && mm.Foreground != "" {
				fmt.Fprintf(w, "roost_foreground_info{%s,process=%q} 1\n", labels, mm.Foreground)
			}
			if mm.Smart != nil {
				available := 0
				if mm.Smart.State == "ok" {
					available = 1
				}
				fmt.Fprintf(w, "roost_smart_available{%s} %d\n", labels, available)
				for _, d := range mm.Smart.Drives {
					driveLabels := fmt.Sprintf("%s,device=%q,model=%q", labels, d.Device, d.Model)
					switch d.Health {
					case "passed":
						fmt.Fprintf(w, "roost_smart_health{%s} 1\n", driveLabels)
					case "failed":
						fmt.Fprintf(w, "roost_smart_health{%s} 0\n", driveLabels)
					}
					if d.TemperatureC != nil {
						fmt.Fprintf(w, "roost_smart_temperature_celsius{%s} %g\n", driveLabels, *d.TemperatureC)
					}
					if d.WearPercent != nil {
						fmt.Fprintf(w, "roost_smart_wear_percent{%s} %g\n", driveLabels, *d.WearPercent)
					}
					if d.ReallocatedSectors != nil {
						fmt.Fprintf(w, "roost_smart_reallocated_sectors{%s} %d\n", driveLabels, *d.ReallocatedSectors)
					}
				}
			}
		}
	})
}
