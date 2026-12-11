package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/roost/internal/protocol"
)

var (
	ErrAgentOffline   = errors.New("agent offline")
	ErrProcessTimeout = errors.New("agent did not answer in time")
	ErrUpdateTimeout  = errors.New("agent update check timed out")
	ErrLogTimeout     = errors.New("agent log request timed out")
	ErrTerminalBusy   = errors.New("terminal session already open")
)

type agentConn struct {
	MachineID string
	conn      *websocket.Conn
	send      chan []byte
	done      chan struct{}
	once      sync.Once
}

func (a *agentConn) Close() {
	a.once.Do(func() {
		close(a.done)
		_ = a.conn.Close()
	})
}

type machineState struct {
	Online     bool
	LastSeen   time.Time
	Metrics    protocol.Metrics
	HasMetrics bool
	Ring       []protocol.Metrics
}

// State is a copy of a machine's live state.
type State struct {
	Online     bool
	LastSeen   time.Time
	Metrics    protocol.Metrics
	HasMetrics bool
	Ring       []protocol.Metrics
}

type terminal struct {
	id   string
	data chan protocol.TermData
	exit chan protocol.TermExit
	done chan struct{}
	once sync.Once
}

func (t *terminal) close() {
	t.once.Do(func() { close(t.done) })
}

// Hub keeps the live view: who is connected and their latest sample plus a
// short sparkline ring. Nothing here is persisted.
type Hub struct {
	mu             sync.RWMutex
	agents         map[string]*agentConn
	state          map[string]*machineState
	pending        map[string]chan []protocol.Process
	pendingUpdates map[string]chan protocol.UpdateStatus
	pendingLogs    map[string]chan protocol.LogChunk
	terminals      map[string]*terminal
	machineTerm    map[string]string
	ringCap        int
	onChange       func()
}

func NewHub(ringCap int) *Hub {
	if ringCap <= 0 {
		ringCap = 120
	}
	return &Hub{
		agents:         map[string]*agentConn{},
		state:          map[string]*machineState{},
		pending:        map[string]chan []protocol.Process{},
		pendingUpdates: map[string]chan protocol.UpdateStatus{},
		pendingLogs:    map[string]chan protocol.LogChunk{},
		terminals:      map[string]*terminal{},
		machineTerm:    map[string]string{},
		ringCap:        ringCap,
	}
}

// SetOnChange installs a callback invoked after live state changes.
func (h *Hub) SetOnChange(fn func()) {
	h.mu.Lock()
	h.onChange = fn
	h.mu.Unlock()
}

func (h *Hub) notify() {
	h.mu.RLock()
	fn := h.onChange
	h.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (h *Hub) Register(machineID string, conn *websocket.Conn) *agentConn {
	ac := &agentConn{
		MachineID: machineID,
		conn:      conn,
		send:      make(chan []byte, 32),
		done:      make(chan struct{}),
	}
	h.mu.Lock()
	if old := h.agents[machineID]; old != nil {
		old.Close()
	}
	h.agents[machineID] = ac
	st := h.state[machineID]
	if st == nil {
		st = &machineState{Ring: make([]protocol.Metrics, 0, h.ringCap)}
		h.state[machineID] = st
	}
	st.Online = true
	st.LastSeen = time.Now()
	h.mu.Unlock()
	h.notify()
	return ac
}

func (h *Hub) Unregister(machineID string, ac *agentConn) {
	h.mu.Lock()
	if h.agents[machineID] == ac {
		delete(h.agents, machineID)
		if st := h.state[machineID]; st != nil {
			st.Online = false
			st.LastSeen = time.Now()
		}
		if sid, ok := h.machineTerm[machineID]; ok {
			if t := h.terminals[sid]; t != nil {
				t.close()
			}
		}
	}
	h.mu.Unlock()
	ac.Close()
	h.notify()
}

func (h *Hub) Touch(machineID string) {
	h.mu.Lock()
	st := h.state[machineID]
	if st != nil {
		st.LastSeen = time.Now()
	}
	h.mu.Unlock()
	if st != nil {
		h.notify()
	}
}

func (h *Hub) UpdateMetrics(machineID string, m protocol.Metrics) {
	h.mu.Lock()
	st := h.state[machineID]
	if st == nil {
		st = &machineState{Ring: make([]protocol.Metrics, 0, h.ringCap)}
		h.state[machineID] = st
	}
	st.Metrics = m
	st.HasMetrics = true
	st.LastSeen = time.Now()
	st.Ring = append(st.Ring, m)
	if len(st.Ring) > h.ringCap {
		st.Ring = st.Ring[len(st.Ring)-h.ringCap:]
	}
	h.mu.Unlock()
	h.notify()
}

func (h *Hub) Get(machineID string) (State, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	st, ok := h.state[machineID]
	if !ok {
		return State{}, false
	}
	return State{
		Online:     st.Online,
		LastSeen:   st.LastSeen,
		Metrics:    st.Metrics,
		HasMetrics: st.HasMetrics,
		Ring:       slices.Clone(st.Ring),
	}, true
}

func (h *Hub) IsOnline(machineID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	st := h.state[machineID]
	return st != nil && st.Online
}

// TerminalBusy reports whether a machine already has a terminal session.
func (h *Hub) TerminalBusy(machineID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, busy := h.machineTerm[machineID]
	return busy
}

// Send queues a frame for a connected agent. It never blocks.
func (h *Hub) Send(machineID string, msg []byte) bool {
	h.mu.RLock()
	ac := h.agents[machineID]
	h.mu.RUnlock()
	if ac == nil {
		return false
	}
	select {
	case ac.send <- msg:
		return true
	case <-ac.done:
		return false
	default:
		return false
	}
}

// Disconnect closes the active agent connection for a machine.
func (h *Hub) Disconnect(machineID string) {
	h.mu.RLock()
	ac := h.agents[machineID]
	h.mu.RUnlock()
	if ac != nil {
		ac.Close()
	}
}

// TriggerUpdate asks a connected agent to check the manifest immediately.
func (h *Hub) TriggerUpdate(machineID string) bool {
	return h.Send(machineID, protocol.Marshal(protocol.TypeCheckUpdate, "", struct{}{}))
}

// RequestUpdate asks an agent to check and waits for its correlated status.
func (h *Hub) RequestUpdate(ctx context.Context, machineID string, ttl time.Duration) (protocol.UpdateStatus, error) {
	id := newRequestID()
	ch := make(chan protocol.UpdateStatus, 1)
	h.mu.Lock()
	h.pendingUpdates[id] = ch
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pendingUpdates, id)
		h.mu.Unlock()
	}()

	if !h.Send(machineID, protocol.Marshal(protocol.TypeCheckUpdate, id, struct{}{})) {
		return protocol.UpdateStatus{}, ErrAgentOffline
	}
	timer := time.NewTimer(ttl)
	defer timer.Stop()
	select {
	case status := <-ch:
		return status, nil
	case <-ctx.Done():
		return protocol.UpdateStatus{}, ctx.Err()
	case <-timer.C:
		return protocol.UpdateStatus{}, ErrUpdateTimeout
	}
}

func (h *Hub) deliverUpdateStatus(id string, status protocol.UpdateStatus) {
	h.mu.Lock()
	ch := h.pendingUpdates[id]
	delete(h.pendingUpdates, id)
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- status:
		default:
		}
	}
}

// RequestProcesses asks an agent for its process list and waits for the
// correlated reply (or a timeout).
func (h *Hub) RequestProcesses(ctx context.Context, machineID string, req protocol.ProcessRequest, ttl time.Duration) ([]protocol.Process, error) {
	id := newRequestID()
	ch := make(chan []protocol.Process, 1)
	h.mu.Lock()
	h.pending[id] = ch
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pending, id)
		h.mu.Unlock()
	}()

	if !h.Send(machineID, protocol.Marshal(protocol.TypeGetProcs, id, req)) {
		return nil, ErrAgentOffline
	}

	timer := time.NewTimer(ttl)
	defer timer.Stop()
	select {
	case procs := <-ch:
		return procs, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, ErrProcessTimeout
	}
}

func (h *Hub) deliverProcesses(id string, procs []protocol.Process) {
	h.mu.Lock()
	ch := h.pending[id]
	delete(h.pending, id)
	h.mu.Unlock()
	if ch != nil {
		ch <- procs
	}
}

// RequestLogs asks an agent for a tail of its configured log file.
func (h *Hub) RequestLogs(ctx context.Context, machineID string, req protocol.LogRequest, ttl time.Duration) (protocol.LogChunk, error) {
	id := newRequestID()
	ch := make(chan protocol.LogChunk, 1)
	h.mu.Lock()
	h.pendingLogs[id] = ch
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pendingLogs, id)
		h.mu.Unlock()
	}()
	if !h.Send(machineID, protocol.Marshal(protocol.TypeGetLogs, id, req)) {
		return protocol.LogChunk{}, ErrAgentOffline
	}
	timer := time.NewTimer(ttl)
	defer timer.Stop()
	select {
	case chunk := <-ch:
		return chunk, nil
	case <-ctx.Done():
		return protocol.LogChunk{}, ctx.Err()
	case <-timer.C:
		return protocol.LogChunk{}, ErrLogTimeout
	}
}

func (h *Hub) deliverLogs(id string, chunk protocol.LogChunk) {
	h.mu.Lock()
	ch := h.pendingLogs[id]
	delete(h.pendingLogs, id)
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- chunk:
		default:
		}
	}
}

// StartTerminal reserves the single terminal slot for a machine.
func (h *Hub) StartTerminal(machineID, sessionID string) (*terminal, error) {
	h.mu.Lock()
	if _, ok := h.machineTerm[machineID]; ok {
		h.mu.Unlock()
		return nil, ErrTerminalBusy
	}
	t := &terminal{
		id:   sessionID,
		data: make(chan protocol.TermData, 256),
		exit: make(chan protocol.TermExit, 1),
		done: make(chan struct{}),
	}
	h.terminals[sessionID] = t
	h.machineTerm[machineID] = sessionID
	h.mu.Unlock()
	h.notify()
	return t, nil
}

func (h *Hub) EndTerminal(sessionID string) {
	h.mu.Lock()
	t := h.terminals[sessionID]
	delete(h.terminals, sessionID)
	for machineID, sid := range h.machineTerm {
		if sid == sessionID {
			delete(h.machineTerm, machineID)
		}
	}
	h.mu.Unlock()
	if t != nil {
		t.close()
		h.notify()
	}
}

func (h *Hub) deliverTermData(sessionID string, data protocol.TermData) {
	h.mu.RLock()
	t := h.terminals[sessionID]
	h.mu.RUnlock()
	if t == nil {
		return
	}
	select {
	case t.data <- data:
	case <-t.done:
	default:
		// shortcut: drop output if the browser cannot keep up
	}
}

func (h *Hub) deliverTermExit(sessionID string, exit protocol.TermExit) {
	h.mu.RLock()
	t := h.terminals[sessionID]
	h.mu.RUnlock()
	if t == nil {
		return
	}
	select {
	case t.exit <- exit:
	default:
	}
}

func newRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
