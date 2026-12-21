package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/roost/internal/protocol"
)

func markMachineOnline(h *Hub, id string) {
	h.mu.Lock()
	if st := h.state[id]; st != nil {
		st.Online = true
	}
	h.mu.Unlock()
}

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
	markMachineOnline(srv.Hub, m.ID)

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

func TestOfflineMachineHidesLiveMetrics(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, token, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	srv := New(store)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/agent/ws", header)
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("read ack: %v", err)
	}
	writeWSEnv(t, conn, protocol.TypeMetrics, "", protocol.Metrics{
		CPU:                42,
		MemUsed:            4,
		MemTotal:           8,
		DiskUsed:           2,
		DiskTotal:          8,
		Disks:              []protocol.DiskUsage{{Device: "/dev/sda1", Mount: "/", Used: 2, Free: 6, Total: 8}},
		UptimeSeconds:      100,
		AgentUptimeSeconds: 50,
	})
	waitHub(t, func() bool {
		st, ok := srv.Hub.Get(m.ID)
		return ok && st.Online && st.HasMetrics
	})

	getDetail := func() (protocol.MachineView, []protocol.Metrics, string) {
		req := httptest.NewRequest(http.MethodGet, "/api/machines/"+m.ID, nil)
		req.SetPathValue("id", m.ID)
		rec := httptest.NewRecorder()
		srv.handleMachineGet(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("detail status = %d", rec.Code)
		}
		var got struct {
			protocol.MachineView
			Ring []protocol.Metrics `json:"ring"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		return got.MachineView, got.Ring, rec.Body.String()
	}

	view, ring, _ := getDetail()
	if !view.Online || view.Metrics == nil || view.Metrics.CPU != 42 || len(ring) != 1 {
		t.Fatalf("online view = %+v ring=%+v", view, ring)
	}

	if err := conn.Close(); err != nil {
		t.Fatalf("close agent: %v", err)
	}
	waitHub(t, func() bool { return !srv.Hub.IsOnline(m.ID) })

	view, ring, body := getDetail()
	if view.Online || view.Metrics != nil || len(ring) != 0 {
		t.Fatalf("offline view = %+v ring=%+v body=%s", view, ring, body)
	}
	if strings.Contains(body, `"metrics"`) || strings.Contains(body, `"ring"`) {
		t.Fatalf("offline detail exposed stale metrics: %s", body)
	}

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	metricsBody := rec.Body.String()
	if !hasMetricLine(metricsBody, "roost_up{", `machine="`+m.ID+`"`) || !strings.Contains(metricsBody, `} 0`+"\n") {
		t.Fatalf("offline agent should have roost_up 0:\n%s", metricsBody)
	}
	for _, metric := range []string{
		"roost_cpu_percent{",
		"roost_mem_used_bytes{",
		"roost_mem_total_bytes{",
		"roost_disk_used_bytes{",
		"roost_disk_total_bytes{",
		"roost_disk_free_bytes{",
		"roost_uptime_seconds{",
		"roost_agent_uptime_seconds{",
		"roost_foreground_info{",
		"roost_smart_available{",
	} {
		if hasMetricLine(metricsBody, metric, "") {
			t.Fatalf("offline agent emitted %s:\n%s", metric, metricsBody)
		}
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
	markMachineOnline(srv.Hub, m.ID)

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

func TestMetricsHandlerEmitsPerDisk(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	srv := New(store)
	srv.Hub.UpdateMetrics(m.ID, protocol.Metrics{
		Disks: []protocol.DiskUsage{
			{Device: "/dev/sda1", Mount: "/", FSType: "ext4", Used: 10, Free: 20, Total: 30},
			{Device: "/dev/sdb1", Mount: "/data", FSType: "xfs", Used: 5, Free: 15, Total: 20},
		},
	})
	markMachineOnline(srv.Hub, m.ID)

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`device="/dev/sda1"`,
		`mountpoint="/"`,
		`mountpoint="/data"`,
		"roost_disk_free_bytes",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("per-disk metric %q missing:\n%s", want, body)
		}
	}
}

func setMachineState(h *Hub, id string, online bool, m protocol.Metrics) {
	h.mu.Lock()
	h.state[id] = &machineState{
		Online:     online,
		LastSeen:   time.Now(),
		Metrics:    m,
		HasMetrics: true,
	}
	h.mu.Unlock()
}

func TestMetricsHandlerIdleSecondsKnownAndUnknown(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	known, _, _ := store.AddMachine("known")
	unknown, _, _ := store.AddMachine("unknown")
	srv := New(store)
	setMachineState(srv.Hub, known.ID, true, protocol.Metrics{IdleSeconds: 42})
	setMachineState(srv.Hub, unknown.ID, true, protocol.Metrics{IdleSeconds: -1})

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `roost_idle_seconds{machine="`+known.ID+`"`) || !strings.Contains(body, " 42\n") {
		t.Fatalf("known idle metric missing:\n%s", body)
	}
	if strings.Contains(body, `roost_idle_seconds{machine="`+unknown.ID+`"`) {
		t.Fatalf("unknown idle metric must be omitted:\n%s", body)
	}
}

func TestMetricsHandlerForegroundInfo(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	online, _, _ := store.AddMachine("online")
	offline, _, _ := store.AddMachine("offline")
	srv := New(store)
	setMachineState(srv.Hub, online.ID, true, protocol.Metrics{Foreground: "Safari"})
	setMachineState(srv.Hub, offline.ID, false, protocol.Metrics{Foreground: "Terminal"})

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	want := fmt.Sprintf(`roost_foreground_info{machine="%s",name="online",hostname="",os="",process="Safari"} 1`, online.ID)
	if !strings.Contains(body, want+"\n") {
		t.Fatalf("missing foreground metric %q:\n%s", want, body)
	}
	if strings.Contains(body, `roost_foreground_info{machine="`+offline.ID+`"`) {
		t.Fatalf("offline foreground metric must be omitted:\n%s", body)
	}
}

func TestMetricsHandlerOmitsIdleWhenOffline(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	offline, _, _ := store.AddMachine("offline")
	srv := New(store)
	setMachineState(srv.Hub, offline.ID, false, protocol.Metrics{IdleSeconds: 42})

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	if strings.Contains(body, `roost_idle_seconds{machine="`+offline.ID+`"`) {
		t.Fatalf("offline idle metric must be omitted:\n%s", body)
	}
}

func hasMetricLine(body, metric, substr string) bool {
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, metric) && strings.Contains(line, substr) {
			return true
		}
	}
	return false
}

func TestMetricsHandlerSmartGauges(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	srv := New(store)
	srv.Hub.UpdateMetrics(m.ID, protocol.Metrics{Smart: &protocol.SmartReport{
		State:     "ok",
		CheckedAt: 1,
		Drives: []protocol.SmartDrive{
			{
				Device:             "/dev/sda",
				Model:              "Samsung SSD 870",
				Health:             "passed",
				TemperatureC:       new(42.5),
				WearPercent:        new(12.0),
				ReallocatedSectors: new(uint64(8)),
			},
			{Device: "/dev/sdb", Health: "failed"},
			{Device: "/dev/nvme0", Health: "unknown"},
		},
	}})
	markMachineOnline(srv.Hub, m.ID)

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	base := fmt.Sprintf(`machine="%s",name="box",hostname="",os=""`, m.ID)
	for _, want := range []string{
		"roost_smart_available{" + base + "} 1\n",
		"roost_smart_health{" + base + `,device="/dev/sda",model="Samsung SSD 870"} 1` + "\n",
		"roost_smart_health{" + base + `,device="/dev/sdb",model=""} 0` + "\n",
		"roost_smart_temperature_celsius{" + base + `,device="/dev/sda",model="Samsung SSD 870"} 42.5` + "\n",
		"roost_smart_wear_percent{" + base + `,device="/dev/sda",model="Samsung SSD 870"} 12` + "\n",
		"roost_smart_reallocated_sectors{" + base + `,device="/dev/sda",model="Samsung SSD 870"} 8` + "\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing metric line %q:\n%s", want, body)
		}
	}
	if hasMetricLine(body, "roost_smart_health", "/dev/nvme0") {
		t.Errorf("unknown health should be omitted:\n%s", body)
	}
	for _, metric := range []string{"roost_smart_temperature_celsius", "roost_smart_wear_percent", "roost_smart_reallocated_sectors"} {
		if hasMetricLine(body, metric, "/dev/sdb") {
			t.Errorf("%s should be omitted for drive without values:\n%s", metric, body)
		}
	}
}

func TestMetricsHandlerSmartUnavailableAndNil(t *testing.T) {
	t.Run("missing tool", func(t *testing.T) {
		store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
		if err != nil {
			t.Fatalf("OpenStore: %v", err)
		}
		m, _, _ := store.AddMachine("box")
		srv := New(store)
		srv.Hub.UpdateMetrics(m.ID, protocol.Metrics{Smart: &protocol.SmartReport{State: "missing_tool", Message: "smartctl not found"}})
		markMachineOnline(srv.Hub, m.ID)

		rec := httptest.NewRecorder()
		srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		body := rec.Body.String()
		base := fmt.Sprintf(`machine="%s",name="box",hostname="",os=""`, m.ID)
		if !strings.Contains(body, "roost_smart_available{"+base+"} 0\n") {
			t.Fatalf("missing unavailable gauge:\n%s", body)
		}
		if hasMetricLine(body, "roost_smart_health", "") {
			t.Fatalf("no drive health sample expected:\n%s", body)
		}
	})

	t.Run("nil report", func(t *testing.T) {
		store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
		if err != nil {
			t.Fatalf("OpenStore: %v", err)
		}
		m, _, _ := store.AddMachine("box")
		srv := New(store)
		srv.Hub.UpdateMetrics(m.ID, protocol.Metrics{CPU: 1})
		markMachineOnline(srv.Hub, m.ID)

		rec := httptest.NewRecorder()
		srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if hasMetricLine(rec.Body.String(), "roost_smart_", "") {
			t.Fatalf("nil SMART report must emit no series:\n%s", rec.Body.String())
		}
	})

	t.Run("partial ok", func(t *testing.T) {
		store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
		if err != nil {
			t.Fatalf("OpenStore: %v", err)
		}
		m, _, _ := store.AddMachine("box")
		srv := New(store)
		srv.Hub.UpdateMetrics(m.ID, protocol.Metrics{Smart: &protocol.SmartReport{
			State:  "ok",
			Drives: []protocol.SmartDrive{{Device: "/dev/sda", Health: "passed"}, {Device: "/dev/sdb", Health: "unknown", Error: "permission denied"}},
		}})
		markMachineOnline(srv.Hub, m.ID)

		rec := httptest.NewRecorder()
		srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		body := rec.Body.String()
		base := fmt.Sprintf(`machine="%s",name="box",hostname="",os=""`, m.ID)
		if !strings.Contains(body, "roost_smart_available{"+base+"} 1\n") {
			t.Fatalf("partial ok should keep available=1:\n%s", body)
		}
	})
}

func TestMachineUpdateStatusAndAvailability(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	store.UpdateAgent(m.ID, protocol.Register{Version: "v1"})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"version":"v2"}`), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	srv := New(store)
	srv.AgentsDir = dir
	rec := protocol.UpdateRecord{Status: "failed", Current: "v1", Target: "v2", Error: "download failed", At: 123}
	if err := store.SetUpdateStatus(m.ID, rec); err != nil {
		t.Fatalf("SetUpdateStatus: %v", err)
	}
	m, _ = store.Machine(m.ID)
	view := srv.machineView(m)
	if view.LatestVersion != "v2" || !view.UpdateAvailable {
		t.Fatalf("availability = latest %q available %v", view.LatestVersion, view.UpdateAvailable)
	}
	if view.Update == nil || view.Update.Status != "failed" || view.Update.Error != "download failed" || view.Update.Target != "v2" {
		t.Fatalf("update = %+v", view.Update)
	}
	reopened, err := OpenStore(filepath.Join(filepath.Dir(store.path), "control.json"))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	rm, _ := reopened.Machine(m.ID)
	if rm.Update == nil || rm.Update.Error != "download failed" {
		t.Fatalf("persisted update = %+v", rm.Update)
	}
}

func TestAgentUpdateStatusPersistsWithEmptyRequestID(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, token, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	srv := New(store)
	ts := httptest.NewServer(srv)
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/agent/ws"
	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("dial agent ws: %v", err)
	}
	msg := protocol.Marshal(protocol.TypeUpdateStatus, "", protocol.UpdateStatus{
		Status: "failed", Current: "v1", Target: "v2", Error: "checksum mismatch",
	})
	if err := conn.WriteMessage(websocket.TextMessage, msg); err != nil {
		t.Fatalf("write update status: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, _ := store.Machine(m.ID)
		if got.Update != nil {
			if got.Update.Status != "failed" || got.Update.Error != "checksum mismatch" || got.Update.Target != "v2" || got.Update.At == 0 {
				t.Fatalf("update = %+v", got.Update)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("update status was not persisted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = conn.Close()
}

func TestMetricsHandlerRequiresBearerToken(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	srv := New(store)
	srv.MetricsToken = "secret"

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	rec = httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid token status = %d", rec.Code)
	}
}

func TestAgentDownload(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "roost-agent_linux_amd64"), []byte("binary"), 0o644); err != nil {
		t.Fatalf("write asset: %v", err)
	}
	srv := New(store)
	srv.AgentsDir = dir

	req := httptest.NewRequest(http.MethodGet, "/download/agent/linux/amd64", nil)
	req.SetPathValue("os", "linux")
	req.SetPathValue("arch", "amd64")
	rec := httptest.NewRecorder()
	srv.handleAgentDownload(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "binary" {
		t.Fatalf("download status=%d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("content type = %q", got)
	}

	betaDir := filepath.Join(dir, "beta")
	if err := os.MkdirAll(betaDir, 0o755); err != nil {
		t.Fatalf("create beta dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(betaDir, "roost-agent_linux_amd64"), []byte("beta-binary"), 0o644); err != nil {
		t.Fatalf("write beta asset: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/download/agent/beta/linux/amd64", nil)
	req.SetPathValue("os", "linux")
	req.SetPathValue("arch", "amd64")
	rec = httptest.NewRecorder()
	srv.handleBetaAgentDownload(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "beta-binary" {
		t.Fatalf("beta download status=%d body=%q", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/download/agent/linux/ppc", nil)
	req.SetPathValue("os", "linux")
	req.SetPathValue("arch", "ppc")
	rec = httptest.NewRecorder()
	srv.handleAgentDownload(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown platform status = %d", rec.Code)
	}
}

func TestAgentIdleHelperDownload(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "roost-agent_windows_idle.exe"), []byte("gui-helper"), 0o644); err != nil {
		t.Fatalf("write helper: %v", err)
	}
	srv := New(store)
	srv.AgentsDir = dir

	for _, path := range []string{"/download/agent-idle/windows/amd64", "/download/agent/windows/idle"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "gui-helper" {
			t.Fatalf("helper download %s status=%d body=%q", path, rec.Code, rec.Body.String())
		}
	}
}

func TestInstallerDownload(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "install-agent.sh"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatalf("write installer: %v", err)
	}
	srv := New(store)
	srv.AgentsDir = dir

	rec := httptest.NewRecorder()
	srv.serveDownload(rec, httptest.NewRequest(http.MethodGet, "/download/install-agent.sh", nil), "install-agent.sh", "text/plain; charset=utf-8")
	if rec.Code != http.StatusOK || rec.Body.String() != "#!/bin/sh\n" {
		t.Fatalf("installer status=%d body=%q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.serveDownload(rec, httptest.NewRequest(http.MethodGet, "/download/install-agent.ps1", nil), "install-agent.ps1", "text/plain; charset=utf-8")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing installer status = %d", rec.Code)
	}
}

func TestTerminalAllowlist(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	srv := New(store)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetPathValue("id", m.ID)
	rec := httptest.NewRecorder()
	srv.handleTerminal(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disabled terminal status = %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(`{"terminal_allowed":true}`))
	req.SetPathValue("id", m.ID)
	rec = httptest.NewRecorder()
	srv.handleMachinePatch(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch status = %d", rec.Code)
	}
	var view protocol.MachineView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode patch: %v", err)
	}
	if !view.TerminalAllowed {
		t.Fatal("terminal allowlist not enabled")
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetPathValue("id", m.ID)
	rec = httptest.NewRecorder()
	srv.handleTerminal(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("enabled offline terminal status = %d", rec.Code)
	}
}

func TestManifestVersionAndBulkCounts(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	store.UpdateAgent(m.ID, protocol.Register{Version: "v1"})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"version":"v1"}`), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	srv := New(store)
	srv.AgentsDir = dir
	if got := srv.manifestVersion(); got != "v1" {
		t.Fatalf("manifestVersion = %q", got)
	}

	rec := httptest.NewRecorder()
	srv.handleAgentsUpdate(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("bulk status = %d", rec.Code)
	}
	var bulk struct {
		Requested int `json:"requested"`
		UpToDate  int `json:"up_to_date"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &bulk); err != nil {
		t.Fatalf("decode bulk: %v", err)
	}
	if bulk.Requested != 0 || bulk.UpToDate != 1 {
		t.Fatalf("bulk = %+v", bulk)
	}
}

func TestServerLiveBroadcast(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	srv := New(store)
	sub := make(chan struct{}, 1)
	srv.liveMu.Lock()
	srv.liveSubs[sub] = struct{}{}
	srv.liveMu.Unlock()

	srv.Hub.UpdateMetrics("m1", protocol.Metrics{CPU: 1})

	select {
	case <-sub:
	default:
		t.Fatal("live subscriber was not notified")
	}
}

func TestQueryInt(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 10},
		{"0", 0},
		{"25", 25},
		{"-1", 10},
		{"x", 10},
	}
	for _, tc := range cases {
		if got := queryInt(tc.in, 10); got != tc.want {
			t.Errorf("queryInt(%q) = %d; want %d", tc.in, got, tc.want)
		}
	}
}

func TestServerSelfMetrics(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	srv := New(store)
	srv.startedAt = time.Now().Add(-time.Hour)

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, name := range []string{
		"roost_server_uptime_seconds",
		"roost_server_goroutines",
		"roost_server_rss_bytes",
		"roost_server_heap_alloc_bytes",
		"roost_server_gc_count",
	} {
		if !strings.Contains(body, name) {
			t.Fatalf("metric %s missing", name)
		}
	}

	rec = httptest.NewRecorder()
	srv.handleServerStats(rec, httptest.NewRequest(http.MethodGet, "/api/server", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("server stats status = %d", rec.Code)
	}
	var stats ServerStats
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	if stats.UptimeSeconds < 3600 || stats.Goroutines < 1 || stats.Version == "" {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}
