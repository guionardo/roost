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

// Hub keeps the live view: who is connected and their latest sample plus a
// short sparkline ring. Nothing here is persisted.
type Hub struct {
	mu      sync.RWMutex
	agents  map[string]*agentConn
	state   map[string]*machineState
	pending map[string]chan []protocol.Process
	ringCap int
}

func NewHub(ringCap int) *Hub {
	if ringCap <= 0 {
		ringCap = 120
	}
	return &Hub{
		agents:  map[string]*agentConn{},
		state:   map[string]*machineState{},
		pending: map[string]chan []protocol.Process{},
		ringCap: ringCap,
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
	}
	h.mu.Unlock()
	ac.Close()
}

func (h *Hub) Touch(machineID string) {
	h.mu.Lock()
	if st := h.state[machineID]; st != nil {
		st.LastSeen = time.Now()
	}
	h.mu.Unlock()
}

func (h *Hub) UpdateMetrics(machineID string, m protocol.Metrics) {
	h.mu.Lock()
	defer h.mu.Unlock()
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

// RequestProcesses asks an agent for its process list and waits for the
// correlated reply (or a timeout).
func (h *Hub) RequestProcesses(ctx context.Context, machineID string, ttl time.Duration) ([]protocol.Process, error) {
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

	if !h.Send(machineID, protocol.Marshal(protocol.TypeGetProcs, id, protocol.ProcessRequest{Limit: 100})) {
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

func newRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
