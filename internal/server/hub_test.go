package server

import (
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

func TestHubTerminalSession(t *testing.T) {
	h := NewHub(4)
	term, err := h.StartTerminal("m1", "s1")
	if err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	if !h.TerminalBusy("m1") {
		t.Fatal("terminal should be busy")
	}
	if _, err := h.StartTerminal("m1", "s2"); !errors.Is(err, ErrTerminalBusy) {
		t.Fatalf("second StartTerminal err = %v, want ErrTerminalBusy", err)
	}

	h.deliverTermData("s1", protocol.TermData{SessionID: "s1", Data: []byte("hi")})
	select {
	case got := <-term.data:
		if string(got.Data) != "hi" {
			t.Fatalf("data = %q", got.Data)
		}
	default:
		t.Fatal("terminal data not delivered")
	}

	h.deliverTermExit("s1", protocol.TermExit{SessionID: "s1", Code: 2})
	select {
	case got := <-term.exit:
		if got.Code != 2 {
			t.Fatalf("exit code = %d", got.Code)
		}
	default:
		t.Fatal("terminal exit not delivered")
	}

	h.EndTerminal("s1")
	if h.TerminalBusy("m1") {
		t.Fatal("terminal should be free after EndTerminal")
	}
	if _, err := h.StartTerminal("m1", "s3"); err != nil {
		t.Fatalf("slot not released: %v", err)
	}
}
