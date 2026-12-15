package server

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/roost/internal/protocol"
)

func TestMaintenanceStorePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.json")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if store.Maintenance() {
		t.Fatal("maintenance should default to false")
	}
	if err := store.SetMaintenance(true); err != nil {
		t.Fatalf("SetMaintenance(true): %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat control store: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("control store mode = %o, want 600", perm)
	}

	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if !reopened.Maintenance() {
		t.Fatal("maintenance true did not persist")
	}
	if err := reopened.SetMaintenance(false); err != nil {
		t.Fatalf("SetMaintenance(false): %v", err)
	}
	again, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen store again: %v", err)
	}
	if again.Maintenance() {
		t.Fatal("maintenance false did not persist")
	}
}

func TestMaintenanceMiddleware(t *testing.T) {
	env := newAuthTestServer(t)
	if err := env.srv.Store.SetMaintenance(true); err != nil {
		t.Fatalf("SetMaintenance: %v", err)
	}

	for _, tc := range []struct {
		name   string
		role   Role
		method string
		path   string
		body   string
	}{
		{name: "viewer read me", role: RoleViewer, method: http.MethodGet, path: "/api/me"},
		{name: "viewer read machines", role: RoleViewer, method: http.MethodGet, path: "/api/machines"},
		{name: "operator read server", role: RoleOperator, method: http.MethodGet, path: "/api/server"},
		{name: "operator create machine", role: RoleOperator, method: http.MethodPost, path: "/api/machines", body: `{"name":"blocked"}`},
		{name: "operator terminal pre-upgrade", role: RoleOperator, method: http.MethodGet, path: "/api/machines/" + env.machineID + "/terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cookie := sessionCookie(t, env.srv, "user", tc.role)
			rec := serveWithSession(env.srv, tc.method, tc.path, tc.body, cookie)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("content-type = %q, want application/json", ct)
			}
			var got map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode body: %v body=%s", err, rec.Body.String())
			}
			if got["error"] != "maintenance mode" {
				t.Fatalf("error = %q, want maintenance mode", got["error"])
			}
		})
	}

	t.Run("unauthenticated still 401", func(t *testing.T) {
		rec := serveWithSession(env.srv, http.MethodGet, "/api/me", "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401; body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("admin unaffected", func(t *testing.T) {
		admin := sessionCookie(t, env.srv, "admin", RoleAdmin)
		rec := serveWithSession(env.srv, http.MethodGet, "/api/me", "", admin)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin me = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		var me map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
			t.Fatalf("decode me: %v", err)
		}
		if maintenance, ok := me["maintenance"].(bool); !ok || !maintenance {
			t.Fatalf("me maintenance = %v, want true", me["maintenance"])
		}
		rec = serveWithSession(env.srv, http.MethodPost, "/api/machines", `{"name":"allowed"}`, admin)
		if rec.Code != http.StatusCreated {
			t.Fatalf("admin create machine = %d, want 201; body=%s", rec.Code, rec.Body.String())
		}
		rec = serveWithSession(env.srv, http.MethodGet, "/api/machines/"+env.machineID+"/terminal", "", admin)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("admin terminal pre-upgrade = %d, want 400; body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestMaintenanceOIDCCallback(t *testing.T) {
	runCallback := func(t *testing.T, role string) *httptest.ResponseRecorder {
		t.Helper()
		a, fake, _ := setupOIDCAuth(t)
		if err := a.store.SetMaintenance(true); err != nil {
			t.Fatalf("SetMaintenance: %v", err)
		}
		start := beginOIDCLogin(t, a)
		q := start.authURL.Query()
		fake.setNonce(q.Get("nonce"))
		fake.setMutate(func(claims map[string]any) {
			claims["realm_access"] = map[string]any{"roles": []any{role}}
		})
		req := httptest.NewRequest(http.MethodGet, "/auth/callback?code=abc&state="+q.Get("state"), nil)
		for _, c := range start.cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		a.OIDCCallback(rec, req)
		return rec
	}

	t.Run("non-admin denied during maintenance", func(t *testing.T) {
		rec := runCallback(t, "roost-viewer")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
		}
		var got map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode body: %v body=%s", err, rec.Body.String())
		}
		if got["error"] != "maintenance mode" {
			t.Fatalf("error = %q, want maintenance mode", got["error"])
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == cookieName && c.Value != "" && c.MaxAge >= 0 {
				t.Fatalf("denied callback set session cookie: %+v", c)
			}
		}
	})

	t.Run("admin allowed during maintenance", func(t *testing.T) {
		rec := runCallback(t, "roost-admin")
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
			t.Fatalf("status = %d location = %q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
		}
		found := false
		for _, c := range rec.Result().Cookies() {
			if c.Name == cookieName && c.Value != "" && c.MaxAge >= 0 {
				found = true
			}
		}
		if !found {
			t.Fatal("admin callback did not set a session cookie")
		}
	})
}

func TestMaintenanceEndpoint(t *testing.T) {
	env := newAuthTestServer(t)

	for _, role := range []Role{RoleViewer, RoleOperator} {
		cookie := sessionCookie(t, env.srv, string(role), role)
		rec := serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":true}`, cookie)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("maintenance toggle as %s = %d, want 403; body=%s", role, rec.Code, rec.Body.String())
		}
	}
	if env.srv.Store.Maintenance() {
		t.Fatal("unauthorized toggle changed maintenance state")
	}

	admin := sessionCookie(t, env.srv, "admin", RoleAdmin)
	rec := serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":`, admin)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid body = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}

	rec = serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":true}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable maintenance = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]bool
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got["maintenance"] {
		t.Fatalf("enable response = %v err=%v", got, err)
	}
	if !env.srv.Store.Maintenance() {
		t.Fatal("store maintenance not enabled")
	}

	rec = serveWithSession(env.srv, http.MethodGet, "/api/me", "", admin)
	var me map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatalf("decode admin me: %v", err)
	}
	if maintenance, ok := me["maintenance"].(bool); !ok || !maintenance {
		t.Fatalf("admin me maintenance = %v, want true", me["maintenance"])
	}
	rec = serveWithSession(env.srv, http.MethodGet, "/api/auth/config", "", nil)
	var cfg map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode auth config: %v", err)
	}
	if maintenance, ok := cfg["maintenance"].(bool); !ok || !maintenance {
		t.Fatalf("auth config maintenance = %v, want true", cfg["maintenance"])
	}

	viewer := sessionCookie(t, env.srv, "viewer", RoleViewer)
	rec = serveWithSession(env.srv, http.MethodGet, "/api/me", "", viewer)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("viewer me during maintenance = %d, want 503", rec.Code)
	}

	rec = serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":false}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable maintenance = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	got = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["maintenance"] {
		t.Fatalf("disable response = %v err=%v", got, err)
	}
	if env.srv.Store.Maintenance() {
		t.Fatal("store maintenance not disabled")
	}
	rec = serveWithSession(env.srv, http.MethodGet, "/api/me", "", viewer)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer me after maintenance = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var viewerMe map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &viewerMe); err != nil {
		t.Fatalf("decode viewer me: %v", err)
	}
	if maintenance, ok := viewerMe["maintenance"].(bool); !ok || maintenance {
		t.Fatalf("viewer me maintenance = %v, want false", viewerMe["maintenance"])
	}
	rec = serveWithSession(env.srv, http.MethodGet, "/api/auth/config", "", nil)
	cfg = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode auth config: %v", err)
	}
	if maintenance, ok := cfg["maintenance"].(bool); !ok || maintenance {
		t.Fatalf("auth config maintenance = %v, want false", cfg["maintenance"])
	}
}

func registryLen(r *connRegistry) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

func TestConnRegistryCloseNonAdmin(t *testing.T) {
	r := newConnRegistry()
	var adminClosed, opClosed, viewerClosed atomic.Int32
	removeAdmin := r.Add("admin", RoleAdmin, time.Now().Add(time.Hour), func() { adminClosed.Add(1) })
	removeOp := r.Add("op", RoleOperator, time.Now().Add(time.Hour), func() { opClosed.Add(1) })
	removeViewer := r.Add("viewer", RoleViewer, time.Now().Add(time.Hour), func() { viewerClosed.Add(1) })
	if got := registryLen(r); got != 3 {
		t.Fatalf("registry len = %d, want 3", got)
	}

	r.CloseNonAdmin()
	if adminClosed.Load() != 0 || opClosed.Load() != 1 || viewerClosed.Load() != 1 {
		t.Fatalf("close counts admin=%d op=%d viewer=%d", adminClosed.Load(), opClosed.Load(), viewerClosed.Load())
	}
	if got := registryLen(r); got != 1 {
		t.Fatalf("registry len after CloseNonAdmin = %d, want 1", got)
	}

	r.CloseNonAdmin()
	if adminClosed.Load() != 0 || opClosed.Load() != 1 || viewerClosed.Load() != 1 {
		t.Fatalf("second close counts admin=%d op=%d viewer=%d", adminClosed.Load(), opClosed.Load(), viewerClosed.Load())
	}

	removeOp()
	removeViewer()
	removeAdmin()
	removeAdmin()
	if got := registryLen(r); got != 0 {
		t.Fatalf("registry len after removes = %d, want 0", got)
	}
}

func TestConnRegistryExpiry(t *testing.T) {
	t.Run("auto closes at expiry", func(t *testing.T) {
		r := newConnRegistry()
		closed := make(chan struct{}, 1)
		remove := r.Add("short", RoleViewer, time.Now().Add(40*time.Millisecond), func() { closed <- struct{}{} })
		defer remove()
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
			t.Fatal("connection was not closed at expiry")
		}
		if got := registryLen(r); got != 0 {
			t.Fatalf("registry len after expiry = %d, want 0", got)
		}
	})

	t.Run("remove stops timer and is idempotent", func(t *testing.T) {
		r := newConnRegistry()
		var closed atomic.Int32
		remove := r.Add("manual", RoleOperator, time.Now().Add(40*time.Millisecond), func() { closed.Add(1) })
		remove()
		remove()
		if got := registryLen(r); got != 0 {
			t.Fatalf("registry len after remove = %d, want 0", got)
		}
		time.Sleep(100 * time.Millisecond)
		if closed.Load() != 0 {
			t.Fatalf("close called %d times after remove", closed.Load())
		}
	})

	t.Run("closeExpired helper", func(t *testing.T) {
		r := newConnRegistry()
		now := time.Now()
		var expiredClosed, futureClosed atomic.Int32
		removeExpired := r.Add("expired", RoleViewer, now.Add(time.Hour), func() { expiredClosed.Add(1) })
		defer removeExpired()
		removeFuture := r.Add("future", RoleOperator, now.Add(2*time.Hour), func() { futureClosed.Add(1) })
		defer removeFuture()
		r.closeExpired(now.Add(30 * time.Minute))
		if expiredClosed.Load() != 0 || futureClosed.Load() != 0 {
			t.Fatalf("premature close expired=%d future=%d", expiredClosed.Load(), futureClosed.Load())
		}
		r.closeExpired(now.Add(90 * time.Minute))
		if expiredClosed.Load() != 1 || futureClosed.Load() != 0 {
			t.Fatalf("close counts expired=%d future=%d", expiredClosed.Load(), futureClosed.Load())
		}
		if got := registryLen(r); got != 1 {
			t.Fatalf("registry len = %d, want 1", got)
		}
	})
}

func newWSTestEnv(t *testing.T) (srv *Server, machineID, token string) {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, token, err := store.AddMachine("ws-box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	if _, err := store.SetTerminalAllowed(m.ID, true); err != nil {
		t.Fatalf("SetTerminalAllowed: %v", err)
	}
	return New(store), m.ID, token
}

func dialWS(t *testing.T, ts *httptest.Server, path string, cookie *http.Cookie, header http.Header) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + path
	if header == nil {
		header = http.Header{}
	}
	if cookie != nil {
		header.Set("Cookie", cookie.String())
	}
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("dial %s: %v (status %d)", path, err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readWSEnv(t *testing.T, conn *websocket.Conn, wantType string, wait time.Duration) protocol.Envelope {
	t.Helper()
	if wait > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(wait))
	}
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read websocket: %v", err)
	}
	env, err := protocol.Decode(data)
	if err != nil {
		t.Fatalf("decode frame %q: %v", string(data), err)
	}
	if env.Type != wantType {
		t.Fatalf("frame type = %q, want %q; frame=%s", env.Type, wantType, string(data))
	}
	return env
}

func expectWSClosed(t *testing.T, conn *websocket.Conn, wait time.Duration) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatalf("websocket stayed open: %v", err)
		}
		return
	}
}

func connectFakeAgent(t *testing.T, ts *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	agent := dialWS(t, ts, "/agent/ws", nil, http.Header{"Authorization": []string{"Bearer " + token}})
	readWSEnv(t, agent, protocol.TypeAck, 2*time.Second)
	return agent
}

func TestWebSocketLiveMaintenance(t *testing.T) {
	srv, machineID, _ := newWSTestEnv(t)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	viewerConn := dialWS(t, ts, "/api/ws", sessionCookie(t, srv, "viewer", RoleViewer), nil)
	operatorConn := dialWS(t, ts, "/api/ws", sessionCookie(t, srv, "operator", RoleOperator), nil)
	adminConn := dialWS(t, ts, "/api/ws", sessionCookie(t, srv, "admin", RoleAdmin), nil)
	readWSEnv(t, viewerConn, "refresh", 2*time.Second)
	readWSEnv(t, operatorConn, "refresh", 2*time.Second)
	readWSEnv(t, adminConn, "refresh", 2*time.Second)

	admin := sessionCookie(t, srv, "admin", RoleAdmin)
	rec := serveWithSession(srv, http.MethodPost, "/api/maintenance", `{"enabled":true}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable maintenance = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	expectWSClosed(t, viewerConn, 2*time.Second)
	expectWSClosed(t, operatorConn, 2*time.Second)

	srv.Hub.UpdateMetrics(machineID, protocol.Metrics{CPU: 12})
	readWSEnv(t, adminConn, "refresh", 2*time.Second)
}

func TestWebSocketTerminalMaintenance(t *testing.T) {
	srv, machineID, token := newWSTestEnv(t)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	agent := connectFakeAgent(t, ts, token)

	operator := sessionCookie(t, srv, "operator", RoleOperator)
	browser := dialWS(t, ts, "/api/machines/"+machineID+"/terminal", operator, nil)
	open := readWSEnv(t, agent, protocol.TypeTermOpen, 2*time.Second)

	admin := sessionCookie(t, srv, "admin", RoleAdmin)
	rec := serveWithSession(srv, http.MethodPost, "/api/maintenance", `{"enabled":true}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable maintenance = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	expectWSClosed(t, browser, 2*time.Second)
	closing := readWSEnv(t, agent, protocol.TypeTermClose, 2*time.Second)
	if closing.ID != open.ID {
		t.Fatalf("term_close id = %q, want %q", closing.ID, open.ID)
	}
}

func TestWebSocketSessionExpiry(t *testing.T) {
	srv, machineID, token := newWSTestEnv(t)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	agent := connectFakeAgent(t, ts, token)

	ttl := srv.Auth.ttl
	srv.Auth.ttl = 2 * time.Second
	operator := sessionCookie(t, srv, "operator", RoleOperator)
	srv.Auth.ttl = ttl
	parsed, err := srv.Auth.parse(operator.Value)
	if err != nil {
		t.Fatalf("parse session: %v", err)
	}

	live := dialWS(t, ts, "/api/ws", operator, nil)
	readWSEnv(t, live, "refresh", 2*time.Second)
	browser := dialWS(t, ts, "/api/machines/"+machineID+"/terminal", operator, nil)
	open := readWSEnv(t, agent, protocol.TypeTermOpen, 2*time.Second)

	wait := max(time.Until(parsed.ExpiresAt)+2*time.Second, 2*time.Second)
	expectWSClosed(t, live, wait)
	expectWSClosed(t, browser, 2*time.Second)
	closing := readWSEnv(t, agent, protocol.TypeTermClose, 2*time.Second)
	if closing.ID != open.ID {
		t.Fatalf("term_close id = %q, want %q", closing.ID, open.ID)
	}
}
