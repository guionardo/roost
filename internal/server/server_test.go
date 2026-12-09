package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/guionardo/roost/internal/protocol"
)

func TestMachineDetailIncludesRing(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	srv := New(store)
	for i := 1; i <= 3; i++ {
		srv.Hub.UpdateMetrics(m.ID, protocol.Metrics{CPU: float64(i)})
	}

	req := httptest.NewRequest(http.MethodGet, "/api/machines/"+m.ID, nil)
	req.SetPathValue("id", m.ID)
	rec := httptest.NewRecorder()
	srv.handleMachineGet(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	var got struct {
		protocol.MachineView
		Ring []protocol.Metrics `json:"ring"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ID != m.ID {
		t.Fatalf("id = %q", got.ID)
	}
	if got.Metrics == nil {
		t.Fatal("expected current metrics")
	}
	if len(got.Ring) != 3 {
		t.Fatalf("ring len = %d", len(got.Ring))
	}
}

func TestMachineDetailNotFound(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	srv := New(store)
	req := httptest.NewRequest(http.MethodGet, "/api/machines/nope", nil)
	req.SetPathValue("id", "nope")
	rec := httptest.NewRecorder()
	srv.handleMachineGet(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestMetricsHandlerIncludesUptime(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	srv := New(store)
	srv.Hub.UpdateMetrics(m.ID, protocol.Metrics{UptimeSeconds: 1234, AgentUptimeSeconds: 567})

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "roost_uptime_seconds") || !strings.Contains(body, " 1234") {
		t.Fatalf("uptime metric missing:\n%s", body)
	}
	if !strings.Contains(body, "roost_agent_uptime_seconds") || !strings.Contains(body, " 567") {
		t.Fatalf("agent uptime metric missing:\n%s", body)
	}
}
