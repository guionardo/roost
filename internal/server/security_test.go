package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestSecurityHeaders(t *testing.T) {
	env := newAuthTestServer(t)

	check := func(name string, rec *httptest.ResponseRecorder, wantNoStore bool) {
		t.Helper()
		h := rec.Header()
		if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s: X-Content-Type-Options = %q, want nosniff", name, got)
		}
		if got := h.Get("X-Frame-Options"); got != "DENY" {
			t.Fatalf("%s: X-Frame-Options = %q, want DENY", name, got)
		}
		if got := h.Get("Referrer-Policy"); got != "no-referrer" {
			t.Fatalf("%s: Referrer-Policy = %q, want no-referrer", name, got)
		}
		csp := h.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, want) {
				t.Fatalf("%s: CSP %q missing %q", name, csp, want)
			}
		}
		cache := h.Get("Cache-Control")
		if wantNoStore && cache != "no-store" {
			t.Fatalf("%s: Cache-Control = %q, want no-store", name, cache)
		}
	}

	rec := serveWithSession(env.srv, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	check("GET /", rec, false)

	cookie := sessionCookie(t, env.srv, "viewer", RoleViewer)
	rec = serveWithSession(env.srv, http.MethodGet, "/api/me", "", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/me status = %d; body=%s", rec.Code, rec.Body.String())
	}
	check("GET /api/me", rec, true)
}

func TestOriginGuard(t *testing.T) {
	t.Run("cross-origin state change rejected", func(t *testing.T) {
		env := newAuthTestServer(t)
		cookie := sessionCookie(t, env.srv, "operator", RoleOperator)
		req := httptest.NewRequest(http.MethodPost, "/api/machines", strings.NewReader(`{"name":"evil"}`))
		req.Header.Set("Origin", "http://evil.example")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("cross-origin POST status = %d, want 403; body=%s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("cross-origin rejection content-type = %q, want application/json", ct)
		}
		if len(env.srv.Store.Machines()) != 1 {
			t.Fatalf("cross-origin POST created a machine: %d machines", len(env.srv.Store.Machines()))
		}
	})

	t.Run("matching origin allowed", func(t *testing.T) {
		env := newAuthTestServer(t)
		cookie := sessionCookie(t, env.srv, "operator", RoleOperator)
		req := httptest.NewRequest(http.MethodPost, "/api/machines", strings.NewReader(`{"name":"samed-origin"}`))
		req.Host = "EXAMPLE.com"
		req.Header.Set("Origin", "http://example.com")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("matching-origin POST status = %d, want 201; body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("missing origin allowed", func(t *testing.T) {
		env := newAuthTestServer(t)
		cookie := sessionCookie(t, env.srv, "operator", RoleOperator)
		rec := serveWithSession(env.srv, http.MethodPost, "/api/machines", `{"name":"cli"}`, cookie)
		if rec.Code != http.StatusCreated {
			t.Fatalf("missing-origin POST status = %d, want 201; body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("cross-origin GET not blocked", func(t *testing.T) {
		env := newAuthTestServer(t)
		cookie := sessionCookie(t, env.srv, "viewer", RoleViewer)
		req := httptest.NewRequest(http.MethodGet, "/api/machines", nil)
		req.Header.Set("Origin", "http://evil.example")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("cross-origin GET status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("websocket upgrade mismatched origin rejected", func(t *testing.T) {
		env := newAuthTestServer(t)
		ts := httptest.NewServer(env.srv)
		t.Cleanup(ts.Close)
		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/ws"
		header := http.Header{}
		header.Set("Origin", "http://evil.example")
		header.Set("Cookie", sessionCookie(t, env.srv, "viewer", RoleViewer).String())
		conn, resp, err := websocket.DefaultDialer.Dial(wsURL, header)
		if err == nil {
			_ = conn.Close()
			t.Fatal("websocket upgrade with mismatched Origin succeeded")
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			status := 0
			if resp != nil {
				status = resp.StatusCode
			}
			t.Fatalf("websocket mismatched origin status = %d, want 403 (err=%v)", status, err)
		}
	})
}

func TestOIDCEndpointThrottle(t *testing.T) {
	newOIDCServer := func(t *testing.T) *Server {
		t.Helper()
		store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
		if err != nil {
			t.Fatalf("OpenStore: %v", err)
		}
		if _, err := store.EnsureUser("u", "p"); err != nil {
			t.Fatalf("EnsureUser: %v", err)
		}
		srv := New(store)
		fake := newFakeOIDC(t, "roost-client")
		cfg := OIDCConfig{
			Issuer:       fake.URL(),
			ClientID:     "roost-client",
			ClientSecret: "super-secret",
			RedirectURL:  "http://localhost/auth/callback",
			RoleMap:      map[string]Role{"roost-admin": RoleAdmin},
		}
		if err := srv.Auth.EnableOIDC(context.Background(), cfg); err != nil {
			t.Fatalf("EnableOIDC: %v", err)
		}
		return srv
	}

	t.Run("oidc login throttled", func(t *testing.T) {
		srv := newOIDCServer(t)
		for i := range 5 {
			rec := serveWithSession(srv, http.MethodGet, "/auth/login", "", nil)
			if rec.Code != http.StatusFound {
				t.Fatalf("GET /auth/login #%d status = %d, want 302; body=%s", i+1, rec.Code, rec.Body.String())
			}
		}
		rec := serveWithSession(srv, http.MethodGet, "/auth/login", "", nil)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("GET /auth/login #6 status = %d, want 429; body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("429 response missing Retry-After")
		}
	})

	t.Run("invalid callback throttled independently", func(t *testing.T) {
		srv := newOIDCServer(t)
		for i := range 5 {
			rec := serveWithSession(srv, http.MethodGet, "/auth/callback?code=abc&state=bad", "", nil)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET /auth/callback #%d status = %d, want 400; body=%s", i+1, rec.Code, rec.Body.String())
			}
		}
		rec := serveWithSession(srv, http.MethodGet, "/auth/callback?code=abc&state=bad", "", nil)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("GET /auth/callback #6 status = %d, want 429; body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("429 response missing Retry-After")
		}
	})

	t.Run("local login unaffected", func(t *testing.T) {
		store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnsureUser("u", "p"); err != nil {
			t.Fatal(err)
		}
		srv := New(store)
		for i := range 6 {
			rec := serveWithSession(srv, http.MethodPost, "/api/login", `{"username":"u","password":"p"}`, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("POST /api/login #%d status = %d, want 200; body=%s", i+1, rec.Code, rec.Body.String())
			}
		}
	})
}
