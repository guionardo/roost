package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/roost/internal/protocol"
	"github.com/guionardo/roost/web"
)

type Server struct {
	Store    *Store
	Hub      *Hub
	Auth     *Auth
	mux      *http.ServeMux
	upgrader websocket.Upgrader
}

func New(store *Store) *Server {
	s := &Server{
		Store: store,
		Hub:   NewHub(120),
		Auth:  NewAuth(store),
		mux:   http.NewServeMux(),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin:     func(*http.Request) bool { return true },
		},
	}
	s.routes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("POST /api/login", s.Auth.Login)
	s.mux.HandleFunc("POST /api/logout", s.Auth.Logout)
	s.mux.Handle("GET /api/me", s.Auth.Require(http.HandlerFunc(s.Auth.Me)))
	s.mux.Handle("GET /api/machines", s.Auth.Require(http.HandlerFunc(s.handleMachines)))
	s.mux.Handle("POST /api/machines", s.Auth.Require(http.HandlerFunc(s.handleMachines)))
	s.mux.Handle("DELETE /api/machines/{id}", s.Auth.Require(http.HandlerFunc(s.handleMachineDelete)))
	s.mux.Handle("GET /api/machines/{id}", s.Auth.Require(http.HandlerFunc(s.handleMachineGet)))
	s.mux.Handle("GET /api/machines/{id}/processes", s.Auth.Require(http.HandlerFunc(s.handleProcesses)))
	s.mux.HandleFunc("GET /agent/ws", s.handleAgentWS)

	static, err := fs.Sub(web.FS, "static")
	if err != nil {
		panic(err)
	}
	s.mux.Handle("GET /", http.FileServerFS(static))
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
	v := protocol.MachineView{
		ID:       m.ID,
		Name:     m.Name,
		Hostname: m.Hostname,
		OS:       m.OS,
		Arch:     m.Arch,
		Version:  m.Version,
		LastSeen: m.LastSeen,
	}
	if st, ok := s.Hub.Get(m.ID); ok {
		v.Online = st.Online
		if !st.LastSeen.IsZero() {
			v.LastSeen = st.LastSeen.Unix()
		}
		if st.HasMetrics {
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
		if st, ok := s.Hub.Get(id); ok {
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
	procs, err := s.Hub.RequestProcesses(ctx, id, 5*time.Second)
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
	w.WriteHeader(http.StatusNoContent)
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

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if after, ok := strings.CutPrefix(h, "Bearer "); ok {
		return strings.TrimSpace(after)
	}
	return ""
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
		}
	}
}

// MetricsHandler renders current gauges in Prometheus text format for the OTEL
// collector's prometheus receiver (ADR-0004).
func (s *Server) MetricsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		fmt.Fprintln(w, "# HELP roost_up Whether the agent is connected.")
		fmt.Fprintln(w, "# TYPE roost_up gauge")
		fmt.Fprintln(w, "# HELP roost_last_seen_seconds Unix time of the last heartbeat.")
		fmt.Fprintln(w, "# TYPE roost_last_seen_seconds gauge")
		fmt.Fprintln(w, "# TYPE roost_cpu_percent gauge")
		fmt.Fprintln(w, "# TYPE roost_mem_used_bytes gauge")
		fmt.Fprintln(w, "# TYPE roost_mem_total_bytes gauge")
		fmt.Fprintln(w, "# TYPE roost_disk_used_bytes gauge")
		fmt.Fprintln(w, "# TYPE roost_disk_total_bytes gauge")
		fmt.Fprintln(w, "# TYPE roost_idle_seconds gauge")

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
			if !ok || !st.HasMetrics {
				continue
			}
			mm := st.Metrics
			fmt.Fprintf(w, "roost_cpu_percent{%s} %g\n", labels, mm.CPU)
			fmt.Fprintf(w, "roost_mem_used_bytes{%s} %d\n", labels, mm.MemUsed)
			fmt.Fprintf(w, "roost_mem_total_bytes{%s} %d\n", labels, mm.MemTotal)
			fmt.Fprintf(w, "roost_disk_used_bytes{%s} %d\n", labels, mm.DiskUsed)
			fmt.Fprintf(w, "roost_disk_total_bytes{%s} %d\n", labels, mm.DiskTotal)
			if mm.IdleSeconds >= 0 {
				fmt.Fprintf(w, "roost_idle_seconds{%s} %g\n", labels, mm.IdleSeconds)
			}
		}
	})
}
