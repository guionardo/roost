package agent

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentServerURLFile(t *testing.T) {
	base := t.TempDir()
	logFile := filepath.Join(base, "agent.log")
	path := DefaultServerURLFile(logFile)
	if path != filepath.Join(base, "server-url.json") {
		t.Fatalf("default path = %q", path)
	}
	if got, err := LoadServerURLFile(path); err != nil || got != "" {
		t.Fatalf("missing file = %q, %v", got, err)
	}
	if err := SaveServerURLFile(path, "ftp://bad"); err == nil {
		t.Fatal("invalid scheme should fail")
	}
	if err := SaveServerURLFile(path, "https://roost.guiosoft.info"); err != nil {
		t.Fatalf("save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file stat = %v err=%v", info, err)
	}
	got, err := LoadServerURLFile(path)
	if err != nil || got != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("load = %q err=%v", got, err)
	}
	if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadServerURLFile(path); err == nil {
		t.Fatal("corrupt file should error")
	}
}

func TestAgentApplyServerURL(t *testing.T) {
	base := t.TempDir()
	statusPath := filepath.Join(base, "status.json")
	urlFile := filepath.Join(base, "server-url.json")
	a := New(Config{
		Version:       "v1",
		ServerURL:     "ws://lan.example:8080/agent/ws",
		LogFile:       filepath.Join(base, "agent.log"),
		StatusFile:    statusPath,
		ServerURLFile: urlFile,
	})
	if got := a.currentServerURL(); got != "ws://lan.example:8080/agent/ws" {
		t.Fatalf("initial url = %q", got)
	}
	oldProbe := probeAgentServerURL
	t.Cleanup(func() { probeAgentServerURL = oldProbe })
	var probed []string
	probeAgentServerURL = func(endpoint, token string) error {
		probed = append(probed, endpoint)
		return nil
	}
	res := a.applyServerURL("https://roost.guiosoft.info")
	if res.Error != "" || res.URL != "wss://roost.guiosoft.info/agent/ws" || res.Previous != "ws://lan.example:8080/agent/ws" {
		t.Fatalf("apply = %+v", res)
	}
	if len(probed) != 1 || probed[0] != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("probed = %v", probed)
	}
	if got := a.currentServerURL(); got != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("current url = %q", got)
	}
	if got, err := LoadServerURLFile(urlFile); err != nil || got != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("saved url = %q err=%v", got, err)
	}
	statusData, err := os.ReadFile(statusPath)
	if err != nil || !strings.Contains(string(statusData), "wss://roost.guiosoft.info/agent/ws") {
		t.Fatalf("status missing new server: %s err=%v", statusData, err)
	}

	res = a.applyServerURL("ftp://bad")
	if res.Error == "" || res.Code == "" {
		t.Fatalf("invalid result = %+v", res)
	}
	if got := a.currentServerURL(); got != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("invalid changed url to %q", got)
	}

	probeAgentServerURL = func(endpoint, token string) error { return errors.New("connection refused") }
	res = a.applyServerURL("https://unreachable.example")
	if res.Error == "" || !strings.Contains(res.Error, "connection refused") {
		t.Fatalf("unreachable result = %+v", res)
	}
	if got, _ := LoadServerURLFile(urlFile); got != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("unreachable changed persisted url to %q", got)
	}

	probeAgentServerURL = func(endpoint, token string) error { return nil }
	a.cfg.ServerURLFile = filepath.Join(base, "missing-dir", "sub", "file.json")
	if err := os.WriteFile(a.cfg.ServerURLFile, nil, 0o600); err == nil {
		t.Fatal("test setup unexpectedly created file")
	}
	res = a.applyServerURL("https://roost.guiosoft.info")
	// Save creates the parent directory on success; verify save error path with an invalid path instead.
	_ = res
	a.cfg.ServerURLFile = filepath.Join(base, "blocked", "server-url.json")
	if err := os.WriteFile(filepath.Join(base, "blocked"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	res = a.applyServerURL("https://roost.guiosoft.info")
	if res.Error == "" {
		t.Fatalf("save failure should error: %+v", res)
	}
	// Status writer update calls should not hang or race.
	time.Sleep(10 * time.Millisecond)
}

func TestAgentNewLoadsPersistedServerURL(t *testing.T) {
	base := t.TempDir()
	logFile := filepath.Join(base, "agent.log")
	urlFile := DefaultServerURLFile(logFile)
	if err := SaveServerURLFile(urlFile, "https://roost.guiosoft.info"); err != nil {
		t.Fatalf("save: %v", err)
	}
	statusPath := filepath.Join(base, "status.json")
	a := New(Config{
		Version:    "v1",
		ServerURL:  "ws://lan.example:8080/agent/ws",
		LogFile:    logFile,
		StatusFile: statusPath,
	})
	if got := a.currentServerURL(); got != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("loaded server url = %q", got)
	}
	if a.cfg.ServerURLFile != urlFile {
		t.Fatalf("server url file = %q, want %q", a.cfg.ServerURLFile, urlFile)
	}
	statusData, err := os.ReadFile(statusPath)
	if err != nil || !strings.Contains(string(statusData), `"server": "wss://roost.guiosoft.info/agent/ws"`) {
		t.Fatalf("status missing persisted server: %s err=%v", statusData, err)
	}

	if err := os.WriteFile(urlFile, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := New(Config{Version: "v1", ServerURL: "ws://lan.example:8080/agent/ws", LogFile: logFile})
	if got := fallback.currentServerURL(); got != "ws://lan.example:8080/agent/ws" {
		t.Fatalf("corrupt persisted url should fall back, got %q", got)
	}
}

func TestDefaultProbeAgentServerURL(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/agent/probe", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good-token" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	endpoint, err := ResolveURL(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := defaultProbeAgentServerURL(endpoint, "good-token"); err != nil {
		t.Fatalf("valid probe: %v", err)
	}
	if err := defaultProbeAgentServerURL(endpoint, "wrong-token"); err == nil || !strings.Contains(err.Error(), "rejected the machine token") {
		t.Fatalf("wrong token probe = %v", err)
	}
}

func TestProbeAgentServerURL(t *testing.T) {
	endpoint, err := ResolveURL("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if err := probeAgentServerURL(endpoint, "token"); err == nil {
		t.Fatal("expected connection error to closed port")
	}
}
