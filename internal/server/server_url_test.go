package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

func TestAgentProbeHTTP(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, token, err := store.AddMachine("probe-box")
	if err != nil {
		t.Fatal(err)
	}
	_ = m
	srv := New(store)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	probe := func(auth string) *http.Response {
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/agent/probe", nil)
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}
	resp := probe("Bearer " + token)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid probe = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("probe Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
	}
	for _, auth := range []string{"", "Bearer wrong", "Basic " + token} {
		if code := probe(auth).StatusCode; code != http.StatusUnauthorized {
			t.Fatalf("probe %q = %d, want 401", auth, code)
		}
	}
}

func TestSetServerURLHTTP(t *testing.T) {
	env := newFileHTTPEnv(t)

	writeWSEnv(t, env.agent, protocol.TypeRegister, "", protocol.Register{
		Hostname: "box", OS: "linux", Arch: "amd64", Version: "v1", ServerURL: "ws://old.example/agent/ws",
	})
	waitHub(t, func() bool {
		m, ok := env.srv.Store.Machine(env.id)
		return ok && m.ServerURL == "ws://old.example/agent/ws"
	})

	ch := doHTTPAsync(fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/server-url", strings.NewReader(`{"url":"https://roost.guiosoft.info"}`), env.operator, -1))
	setReq := readWSEnv(t, env.agent, protocol.TypeSetServerURL, 2*time.Second)
	var req protocol.SetServerURLRequest
	if err := protocol.Into(setReq, &req); err != nil || req.URL != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("set_server_url request = %+v err=%v", req, err)
	}
	writeWSEnv(t, env.agent, protocol.TypeServerURLResult, setReq.ID, protocol.ServerURLResult{
		URL: req.URL, Previous: "ws://old.example/agent/ws",
	})
	res := waitHTTPResult(t, ch, 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusOK {
		t.Fatalf("set server url = %v err=%v body=%s", res.resp, res.err, res.body)
	}
	var got protocol.ServerURLResult
	if err := json.Unmarshal(res.body, &got); err != nil || got.URL != "wss://roost.guiosoft.info/agent/ws" || got.Previous != "ws://old.example/agent/ws" {
		t.Fatalf("response = %s err=%v", res.body, err)
	}
	m, _ := env.srv.Store.Machine(env.id)
	if m.ServerURL != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("stored server url = %q", m.ServerURL)
	}

	badURL := fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/server-url", strings.NewReader(`{"url":"ftp://bad"}`), env.operator, -1)
	res = waitHTTPResult(t, doHTTPAsync(badURL), 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid server URL = %v err=%v body=%s", res.resp, res.err, res.body)
	}

	errCh := doHTTPAsync(fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/server-url", strings.NewReader(`{"url":"https://unreachable.example"}`), env.operator, -1))
	errReq := readWSEnv(t, env.agent, protocol.TypeSetServerURL, 2*time.Second)
	writeWSEnv(t, env.agent, protocol.TypeServerURLResult, errReq.ID, protocol.ServerURLResult{Code: protocol.FileErrIO, Error: "health check failed"})
	res = waitHTTPResult(t, errCh, 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(res.body), "health check failed") {
		t.Fatalf("agent server URL error = %v err=%v body=%s", res.resp, res.err, res.body)
	}
	m, _ = env.srv.Store.Machine(env.id)
	if m.ServerURL != "wss://roost.guiosoft.info/agent/ws" {
		t.Fatalf("failed update changed stored server url to %q", m.ServerURL)
	}

	offline := newFileHTTPEnv(t)
	_ = offline.agent.Close()
	waitHub(t, func() bool { return !offline.srv.Hub.IsOnline(offline.id) })
	offReq := fileHTTPReq(t, offline, http.MethodPut, "/api/machines/"+offline.id+"/server-url", strings.NewReader(`{"url":"https://roost.guiosoft.info"}`), offline.operator, -1)
	res = waitHTTPResult(t, doHTTPAsync(offReq), 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("offline set server URL = %v err=%v body=%s", res.resp, res.err, res.body)
	}
}
