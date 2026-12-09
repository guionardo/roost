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
	_, err := h.RequestProcesses(t.Context(), "missing", time.Second)
	if !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("err = %v, want ErrAgentOffline", err)
	}
}
