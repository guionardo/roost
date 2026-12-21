package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/roost/internal/protocol"
)

const (
	terminalReplayLimit = 128 << 10
	terminalReplayChunk = 32 << 10
)

var (
	ErrAgentOffline     = errors.New("agent offline")
	ErrProcessTimeout   = errors.New("agent did not answer in time")
	ErrUpdateTimeout    = errors.New("agent update check timed out")
	ErrLogTimeout       = errors.New("agent log request timed out")
	ErrTerminalBusy     = errors.New("terminal session already open")
	ErrTerminalNotFound = errors.New("terminal session not found")
	terminalResumeGrace = 2 * time.Minute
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

type terminalOwner struct {
	role    Role
	expires time.Time
}

type termChunk struct {
	offset int64
	data   []byte
}

type terminalAttachment struct {
	data    chan protocol.TermData
	exit    chan protocol.TermExit
	done    chan struct{}
	once    sync.Once
	resumed bool
}

func newTerminalAttachment() *terminalAttachment {
	return &terminalAttachment{
		data: make(chan protocol.TermData, 256),
		exit: make(chan protocol.TermExit, 1),
		done: make(chan struct{}),
	}
}

func (a *terminalAttachment) close() {
	a.once.Do(func() { close(a.done) })
}

func (a *terminalAttachment) closeResumed() {
	a.resumed = true
	a.close()
}

func (a *terminalAttachment) wasResumed() bool { return a.resumed }

type terminal struct {
	id          string
	machineID   string
	token       string
	owner       terminalOwner
	chunks      []termChunk
	totalOffset int64
	attached    *terminalAttachment
	timer       *time.Timer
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
	fileChannels   map[string]chan protocol.Envelope
	onAgentReset   func(string)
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
		fileChannels:   map[string]chan protocol.Envelope{},
		ringCap:        ringCap,
	}
}

func (h *Hub) SetOnAgentReset(fn func(string)) {
	h.mu.Lock()
	h.onAgentReset = fn
	h.mu.Unlock()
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

func (h *Hub) removeAgentTerminalLocked(machineID string) (*terminalAttachment, string) {
	sid, ok := h.machineTerm[machineID]
	if !ok {
		return nil, ""
	}
	t := h.terminals[sid]
	if t == nil {
		delete(h.machineTerm, machineID)
		return nil, ""
	}
	h.removeTerminalLocked(sid, t)
	att := t.attached
	t.attached = nil
	return att, sid
}

func deliverAgentDisconnected(att *terminalAttachment, sessionID string) {
	if att == nil {
		return
	}
	select {
	case att.exit <- protocol.TermExit{SessionID: sessionID, Code: -1, Error: "agent disconnected"}:
	default:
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
	att, termSID := h.removeAgentTerminalLocked(machineID)
	reset := h.onAgentReset
	h.agents[machineID] = ac
	st := h.state[machineID]
	if st == nil {
		st = &machineState{Ring: make([]protocol.Metrics, 0, h.ringCap)}
		h.state[machineID] = st
	}
	st.Online = true
	st.LastSeen = time.Now()
	h.mu.Unlock()
	deliverAgentDisconnected(att, termSID)
	if reset != nil {
		reset(machineID)
	}
	h.notify()
	return ac
}

func (h *Hub) Unregister(machineID string, ac *agentConn) {
	var att *terminalAttachment
	var termSID string
	var reset func(string)
	removed := false
	h.mu.Lock()
	if h.agents[machineID] == ac {
		delete(h.agents, machineID)
		if st := h.state[machineID]; st != nil {
			st.Online = false
			st.LastSeen = time.Now()
			st.Metrics = protocol.Metrics{}
			st.HasMetrics = false
			st.Ring = nil
		}
		att, termSID = h.removeAgentTerminalLocked(machineID)
		reset = h.onAgentReset
		removed = true
	}
	h.mu.Unlock()
	if removed {
		deliverAgentDisconnected(att, termSID)
		if reset != nil {
			reset(machineID)
		}
	}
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

// TerminalSessionID returns the active terminal session id for a machine.
func (h *Hub) TerminalSessionID(machineID string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.machineTerm[machineID]
}

// TerminalStatus returns busy/session id atomically.
func (h *Hub) TerminalStatus(machineID string) (bool, string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	sid := h.machineTerm[machineID]
	return sid != "", sid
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
func (h *Hub) StartTerminal(machineID, sessionID string, owner terminalOwner) (*terminal, error) {
	h.mu.Lock()
	if _, ok := h.machineTerm[machineID]; ok {
		h.mu.Unlock()
		return nil, ErrTerminalBusy
	}
	t := &terminal{
		id:        sessionID,
		machineID: machineID,
		token:     newResumeToken(),
		owner:     owner,
	}
	h.terminals[sessionID] = t
	h.machineTerm[machineID] = sessionID
	h.mu.Unlock()
	h.notify()
	return t, nil
}

func (h *Hub) LookupTerminal(machineID, token string) (string, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	sid, ok := h.machineTerm[machineID]
	if !ok {
		return "", ErrTerminalNotFound
	}
	t := h.terminals[sid]
	if t == nil || subtle.ConstantTimeCompare([]byte(t.token), []byte(token)) != 1 {
		return "", ErrTerminalNotFound
	}
	if !t.owner.expires.IsZero() && !time.Now().Before(t.owner.expires) {
		return "", ErrTerminalNotFound
	}
	return sid, nil
}

func (h *Hub) AttachTerminal(sessionID string, offset int64) (*terminalAttachment, []protocol.TermData, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.terminals[sessionID]
	if t == nil {
		return nil, nil, ErrTerminalNotFound
	}
	if old := t.attached; old != nil {
		old.closeResumed()
	}
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	att := newTerminalAttachment()
	t.attached = att
	return att, t.replayLocked(offset), nil
}

func (h *Hub) DetachTerminal(sessionID string, att *terminalAttachment) {
	h.mu.Lock()
	t := h.terminals[sessionID]
	if t == nil || t.attached != att {
		h.mu.Unlock()
		return
	}
	t.attached = nil
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	delay := terminalResumeGrace
	if !t.owner.expires.IsZero() {
		if until := time.Until(t.owner.expires); until < delay {
			delay = until
		}
	}
	if delay <= 0 {
		h.mu.Unlock()
		h.expireTerminal(sessionID)
		return
	}
	t.timer = time.AfterFunc(delay, func() { h.expireTerminal(sessionID) })
	h.mu.Unlock()
}

func (h *Hub) expireTerminal(sessionID string) {
	h.mu.Lock()
	t := h.terminals[sessionID]
	if t == nil || t.attached != nil {
		h.mu.Unlock()
		return
	}
	h.removeTerminalLocked(sessionID, t)
	h.mu.Unlock()
	h.Send(t.machineID, protocol.Marshal(protocol.TypeTermClose, sessionID, struct{}{}))
	h.notify()
}

func (h *Hub) removeTerminalLocked(sessionID string, t *terminal) {
	delete(h.terminals, sessionID)
	if current, ok := h.machineTerm[t.machineID]; ok && current == sessionID {
		delete(h.machineTerm, t.machineID)
	}
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
}

func (h *Hub) TerminateTerminal(sessionID string) {
	h.mu.Lock()
	t := h.terminals[sessionID]
	if t == nil {
		h.mu.Unlock()
		return
	}
	h.removeTerminalLocked(sessionID, t)
	att := t.attached
	t.attached = nil
	h.mu.Unlock()
	if att != nil {
		att.close()
	}
	h.Send(t.machineID, protocol.Marshal(protocol.TypeTermClose, sessionID, struct{}{}))
	h.notify()
}

func (h *Hub) TerminateNonAdminTerminals() {
	type target struct {
		machineID string
		sessionID string
	}
	h.mu.Lock()
	var targets []target
	var attachments []*terminalAttachment
	for sid, t := range h.terminals {
		if t.owner.role == RoleAdmin {
			continue
		}
		h.removeTerminalLocked(sid, t)
		if att := t.attached; att != nil {
			attachments = append(attachments, att)
			t.attached = nil
		}
		targets = append(targets, target{machineID: t.machineID, sessionID: sid})
	}
	h.mu.Unlock()
	for _, att := range attachments {
		att.close()
	}
	for _, target := range targets {
		h.Send(target.machineID, protocol.Marshal(protocol.TypeTermClose, target.sessionID, struct{}{}))
	}
	if len(targets) > 0 {
		h.notify()
	}
}

func (h *Hub) EndTerminal(sessionID string) {
	h.mu.Lock()
	t := h.terminals[sessionID]
	if t == nil {
		h.mu.Unlock()
		return
	}
	h.removeTerminalLocked(sessionID, t)
	att := t.attached
	t.attached = nil
	h.mu.Unlock()
	if att != nil {
		att.close()
	}
	h.notify()
}

func (t *terminal) appendOutputLocked(data []byte) int64 {
	offset := t.totalOffset
	if len(data) == 0 {
		return offset
	}
	chunk := append([]byte(nil), data...)
	t.chunks = append(t.chunks, termChunk{offset: offset, data: chunk})
	t.totalOffset += int64(len(chunk))
	t.trimLocked()
	return offset
}

func (t *terminal) trimLocked() {
	minOffset := t.totalOffset - int64(terminalReplayLimit)
	for len(t.chunks) > 0 && t.chunks[0].offset < minOffset {
		c := t.chunks[0]
		end := c.offset + int64(len(c.data))
		if end <= minOffset {
			t.chunks[0] = termChunk{}
			t.chunks = t.chunks[1:]
			continue
		}
		cut := minOffset - c.offset
		tail := append([]byte(nil), c.data[cut:]...)
		t.chunks[0] = termChunk{offset: minOffset, data: tail}
		break
	}
}

func (t *terminal) replayLocked(offset int64) []protocol.TermData {
	if len(t.chunks) == 0 || t.totalOffset == 0 {
		return nil
	}
	oldest := t.chunks[0].offset
	start := max(offset, oldest)
	if start >= t.totalOffset {
		return nil
	}
	var out []protocol.TermData
	for _, c := range t.chunks {
		end := c.offset + int64(len(c.data))
		if end <= start {
			continue
		}
		skip := max(start-c.offset, 0)
		pos := c.offset + skip
		rest := c.data[skip:]
		for len(rest) > 0 {
			n := min(len(rest), terminalReplayChunk)
			frame := append([]byte(nil), rest[:n]...)
			out = append(out, protocol.TermData{SessionID: t.id, Data: frame, Offset: pos})
			pos += int64(n)
			rest = rest[n:]
		}
	}
	return out
}

func (h *Hub) deliverTermData(sessionID string, data protocol.TermData) {
	h.mu.Lock()
	t := h.terminals[sessionID]
	if t == nil {
		h.mu.Unlock()
		return
	}
	data.SessionID = sessionID
	data.Offset = t.appendOutputLocked(data.Data)
	att := t.attached
	h.mu.Unlock()
	if att == nil {
		return
	}
	select {
	case <-att.done:
		return
	default:
	}
	select {
	case att.data <- data:
	case <-att.done:
	default:
		// shortcut: drop output if the browser cannot keep up
	}
}

func (h *Hub) deliverTermExit(sessionID string, exit protocol.TermExit) {
	h.mu.Lock()
	t := h.terminals[sessionID]
	if t == nil {
		h.mu.Unlock()
		return
	}
	h.removeTerminalLocked(sessionID, t)
	att := t.attached
	t.attached = nil
	h.mu.Unlock()
	if att != nil {
		select {
		case att.exit <- exit:
		default:
		}
	}
	h.notify()
}

func newRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newResumeToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
