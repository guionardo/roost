package server

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

func TestHubDeliverProcesses(t *testing.T) {
	h := NewHub(4)
	ch := make(chan []protocol.Process, 1)
	h.mu.Lock()
	h.pending["req"] = ch
	h.mu.Unlock()

	h.deliverProcesses("req", []protocol.Process{{PID: 7, Name: "init"}})

	select {
	case got := <-ch:
		if len(got) != 1 || got[0].PID != 7 {
			t.Fatalf("got %+v", got)
		}
	default:
		t.Fatal("no delivery")
	}
	if _, ok := h.pending["req"]; ok {
		t.Fatal("pending entry should be cleared")
	}
}

func TestRequestProcessesOffline(t *testing.T) {
	h := NewHub(4)
	_, err := h.RequestProcesses(t.Context(), "missing", protocol.ProcessRequest{Limit: 100}, time.Second)
	if !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("err = %v, want ErrAgentOffline", err)
	}
}

func TestTriggerUpdate(t *testing.T) {
	h := NewHub(4)
	ac := &agentConn{send: make(chan []byte, 1), done: make(chan struct{})}
	h.mu.Lock()
	h.agents["m1"] = ac
	h.mu.Unlock()
	if !h.TriggerUpdate("m1") {
		t.Fatal("trigger should be queued")
	}
	select {
	case msg := <-ac.send:
		env, err := protocol.Decode(msg)
		if err != nil || env.Type != protocol.TypeCheckUpdate {
			t.Fatalf("frame = %+v, err = %v", env, err)
		}
	default:
		t.Fatal("no update trigger delivered")
	}
	if h.TriggerUpdate("missing") {
		t.Fatal("offline machine should not accept a trigger")
	}
}

func TestRequestUpdate(t *testing.T) {
	h := NewHub(4)
	ac := &agentConn{send: make(chan []byte, 1), done: make(chan struct{})}
	h.mu.Lock()
	h.agents["m1"] = ac
	h.mu.Unlock()
	go func() {
		msg := <-ac.send
		env, err := protocol.Decode(msg)
		if err == nil {
			h.deliverUpdateStatus(env.ID, protocol.UpdateStatus{
				Status:  "up_to_date",
				Current: "v1",
				Target:  "v1",
			})
		}
	}()
	status, err := h.RequestUpdate(t.Context(), "m1", time.Second)
	if err != nil {
		t.Fatalf("RequestUpdate: %v", err)
	}
	if status.Status != "up_to_date" || status.Current != "v1" {
		t.Fatalf("status = %+v", status)
	}
	if _, err := h.RequestUpdate(t.Context(), "missing", time.Second); !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("missing err = %v", err)
	}
}

func TestRequestLogs(t *testing.T) {
	h := NewHub(4)
	ac := &agentConn{send: make(chan []byte, 1), done: make(chan struct{})}
	h.mu.Lock()
	h.agents["m1"] = ac
	h.mu.Unlock()
	go func() {
		msg := <-ac.send
		env, err := protocol.Decode(msg)
		if err == nil {
			h.deliverLogs(env.ID, protocol.LogChunk{Content: "hello\n", Size: 6})
		}
	}()
	chunk, err := h.RequestLogs(t.Context(), "m1", protocol.LogRequest{MaxBytes: 100}, time.Second)
	if err != nil {
		t.Fatalf("RequestLogs: %v", err)
	}
	if chunk.Content != "hello\n" || chunk.Size != 6 {
		t.Fatalf("chunk = %+v", chunk)
	}
	if _, err := h.RequestLogs(t.Context(), "missing", protocol.LogRequest{}, time.Second); !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("missing err = %v", err)
	}
}

func waitHub(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met before deadline")
}

func seedAgent(h *Hub, machineID string) *agentConn {
	ac := &agentConn{send: make(chan []byte, 8), done: make(chan struct{})}
	h.mu.Lock()
	h.agents[machineID] = ac
	h.mu.Unlock()
	return ac
}

func readAgentFrame(t *testing.T, ac *agentConn, wantType string) protocol.Envelope {
	t.Helper()
	select {
	case msg := <-ac.send:
		env, err := protocol.Decode(msg)
		if err != nil {
			t.Fatalf("decode frame: %v", err)
		}
		if env.Type != wantType {
			t.Fatalf("frame type = %q, want %q", env.Type, wantType)
		}
		return env
	case <-time.After(time.Second):
		t.Fatalf("no %s frame received", wantType)
		return protocol.Envelope{}
	}
}

func TestHubTerminalSession(t *testing.T) {
	h := NewHub(4)
	term, err := h.StartTerminal("m1", "s1", terminalOwner{role: RoleOperator})
	if err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	if term.token == "" || len(term.token) != 64 {
		t.Fatalf("token = %q, want 64 hex chars", term.token)
	}
	if h.TerminalSessionID("m1") != "s1" {
		t.Fatalf("session id = %q", h.TerminalSessionID("m1"))
	}
	if _, err := h.StartTerminal("m1", "s2", terminalOwner{role: RoleOperator}); !errors.Is(err, ErrTerminalBusy) {
		t.Fatalf("second StartTerminal err = %v, want ErrTerminalBusy", err)
	}
	if sid, err := h.LookupTerminal("m1", term.token); err != nil || sid != "s1" {
		t.Fatalf("LookupTerminal = %q, %v", sid, err)
	}
	if _, err := h.LookupTerminal("m1", "bad"); !errors.Is(err, ErrTerminalNotFound) {
		t.Fatalf("bad token err = %v, want ErrTerminalNotFound", err)
	}
	h.TerminateTerminal("s1")
	if h.TerminalBusy("m1") || h.TerminalSessionID("m1") != "" {
		t.Fatal("session should be freed after TerminateTerminal")
	}
	if _, err := h.StartTerminal("m1", "s3", terminalOwner{role: RoleOperator}); err != nil {
		t.Fatalf("slot not released: %v", err)
	}
}

func TestHubTerminalAttachReplayAndTrim(t *testing.T) {
	h := NewHub(4)
	if _, err := h.StartTerminal("m1", "s1", terminalOwner{role: RoleOperator}); err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	att, replay, err := h.AttachTerminal("s1", 0)
	if err != nil || len(replay) != 0 {
		t.Fatalf("initial attach replay=%v err=%v", replay, err)
	}
	h.deliverTermData("s1", protocol.TermData{SessionID: "s1", Data: []byte("hello")})
	select {
	case got := <-att.data:
		if string(got.Data) != "hello" || got.Offset != 0 {
			t.Fatalf("live frame = offset %d data %q", got.Offset, got.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("live data not delivered")
	}
	h.DetachTerminal("s1", att)
	h.deliverTermData("s1", protocol.TermData{SessionID: "s1", Data: []byte("world")})

	att2, replay, err := h.AttachTerminal("s1", 5)
	if err != nil || len(replay) != 1 || replay[0].Offset != 5 || string(replay[0].Data) != "world" {
		t.Fatalf("resume replay = %+v, err=%v", replay, err)
	}
	if len(att2.data) != 0 {
		t.Fatal("replay should not duplicate onto live channel")
	}
	_, replay, err = h.AttachTerminal("s1", 0)
	if err != nil || len(replay) != 2 || replay[0].Offset != 0 || string(replay[0].Data) != "hello" ||
		replay[1].Offset != 5 || string(replay[1].Data) != "world" {
		t.Fatalf("full replay = %+v, err=%v", replay, err)
	}
	_, replay, err = h.AttachTerminal("s1", 9999)
	if err != nil || len(replay) != 0 {
		t.Fatalf("ahead replay = %+v, err=%v", replay, err)
	}

	big := bytes.Repeat([]byte("x"), 32*1024)
	for range 5 {
		h.deliverTermData("s1", protocol.TermData{SessionID: "s1", Data: big})
	}
	total := int64(10 + 5*32*1024)
	_, replay, err = h.AttachTerminal("s1", 0)
	if err != nil {
		t.Fatalf("trim attach: %v", err)
	}
	wantStart := total - int64(terminalReplayLimit)
	if len(replay) == 0 || replay[0].Offset != wantStart {
		t.Fatalf("trim replay first = %+v, want offset %d", replay, wantStart)
	}
	sum := int64(0)
	lastEnd := int64(0)
	for _, f := range replay {
		if len(f.Data) > terminalReplayChunk {
			t.Fatalf("frame too large: %d", len(f.Data))
		}
		if f.Offset != wantStart+sum {
			t.Fatalf("frame offset = %d, want %d", f.Offset, wantStart+sum)
		}
		sum += int64(len(f.Data))
		lastEnd = f.Offset + int64(len(f.Data))
	}
	if sum != int64(terminalReplayLimit) || lastEnd != total {
		t.Fatalf("replay sum=%d lastEnd=%d, want %d/%d", sum, lastEnd, terminalReplayLimit, total)
	}
}

func TestHubTerminalTakeoverAndExit(t *testing.T) {
	h := NewHub(4)
	if _, err := h.StartTerminal("m1", "s1", terminalOwner{role: RoleOperator}); err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	a1, _, err := h.AttachTerminal("s1", 0)
	if err != nil {
		t.Fatalf("attach a1: %v", err)
	}
	a2, _, err := h.AttachTerminal("s1", 0)
	if err != nil {
		t.Fatalf("attach a2: %v", err)
	}
	select {
	case <-a1.done:
	default:
		t.Fatal("old attachment should be closed on takeover")
	}
	h.deliverTermData("s1", protocol.TermData{SessionID: "s1", Data: []byte("hi")})
	select {
	case got := <-a2.data:
		if string(got.Data) != "hi" {
			t.Fatalf("data = %q", got.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("data not delivered to new attachment")
	}
	if len(a1.data) != 0 {
		t.Fatal("old attachment received data after takeover")
	}

	h.deliverTermExit("s1", protocol.TermExit{SessionID: "s1", Code: 7})
	if h.TerminalBusy("m1") {
		t.Fatal("slot should be freed on exit")
	}
	select {
	case got := <-a2.exit:
		if got.Code != 7 {
			t.Fatalf("exit code = %d", got.Code)
		}
	case <-time.After(time.Second):
		t.Fatal("exit not delivered")
	}

	if _, err := h.StartTerminal("m2", "s3", terminalOwner{role: RoleOperator}); err != nil {
		t.Fatalf("StartTerminal m2: %v", err)
	}
	h.deliverTermExit("s3", protocol.TermExit{SessionID: "s3", Code: 0})
	if h.TerminalBusy("m2") {
		t.Fatal("detached exit should free slot")
	}
}

func TestHubTerminalGraceExpiry(t *testing.T) {
	old := terminalResumeGrace
	terminalResumeGrace = 40 * time.Millisecond
	t.Cleanup(func() { terminalResumeGrace = old })

	h := NewHub(4)
	ac := seedAgent(h, "m1")
	if _, err := h.StartTerminal("m1", "s1", terminalOwner{role: RoleOperator}); err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	att, _, _ := h.AttachTerminal("s1", 0)
	h.DetachTerminal("s1", att)
	waitHub(t, func() bool { return !h.TerminalBusy("m1") })
	env := readAgentFrame(t, ac, protocol.TypeTermClose)
	if env.ID != "s1" {
		t.Fatalf("term_close id = %q", env.ID)
	}
}

func TestHubTerminalOwnerExpiry(t *testing.T) {
	old := terminalResumeGrace
	terminalResumeGrace = time.Hour
	t.Cleanup(func() { terminalResumeGrace = old })

	h := NewHub(4)
	ac := seedAgent(h, "m1")
	if _, err := h.StartTerminal("m1", "s1", terminalOwner{role: RoleOperator, expires: time.Now().Add(40 * time.Millisecond)}); err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	att, _, _ := h.AttachTerminal("s1", 0)
	h.DetachTerminal("s1", att)
	waitHub(t, func() bool { return !h.TerminalBusy("m1") })
	env := readAgentFrame(t, ac, protocol.TypeTermClose)
	if env.ID != "s1" {
		t.Fatalf("term_close id = %q", env.ID)
	}
}

func TestHubTerminalExpiredAndStatus(t *testing.T) {
	h := NewHub(4)
	term, err := h.StartTerminal("m1", "s1", terminalOwner{role: RoleOperator, expires: time.Now().Add(-time.Second)})
	if err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	busy, sid := h.TerminalStatus("m1")
	if !busy || sid != "s1" {
		t.Fatalf("TerminalStatus = %v, %q", busy, sid)
	}
	if _, err := h.LookupTerminal("m1", term.token); !errors.Is(err, ErrTerminalNotFound) {
		t.Fatalf("expired lookup err = %v, want ErrTerminalNotFound", err)
	}
	h.TerminateTerminal("s1")
	busy, sid = h.TerminalStatus("m1")
	if busy || sid != "" {
		t.Fatalf("after terminate TerminalStatus = %v, %q", busy, sid)
	}
}

func TestHubTerminateNonAdminTerminals(t *testing.T) {
	h := NewHub(4)
	opAgent := seedAgent(h, "m1")
	adminAgent := seedAgent(h, "m2")
	if _, err := h.StartTerminal("m1", "s1", terminalOwner{role: RoleOperator}); err != nil {
		t.Fatalf("operator start: %v", err)
	}
	if _, err := h.StartTerminal("m2", "s2", terminalOwner{role: RoleAdmin}); err != nil {
		t.Fatalf("admin start: %v", err)
	}
	_, _, _ = h.AttachTerminal("s1", 0)
	_, _, _ = h.AttachTerminal("s2", 0)
	h.TerminateNonAdminTerminals()
	if h.TerminalBusy("m1") {
		t.Fatal("non-admin session should be terminated")
	}
	if !h.TerminalBusy("m2") {
		t.Fatal("admin session should remain")
	}
	env := readAgentFrame(t, opAgent, protocol.TypeTermClose)
	if env.ID != "s1" {
		t.Fatalf("operator term_close id = %q", env.ID)
	}
	select {
	case msg := <-adminAgent.send:
		t.Fatalf("admin agent should not receive frame: %s", msg)
	default:
	}
}
