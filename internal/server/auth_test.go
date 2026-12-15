package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newAuth(t *testing.T) *Auth {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if _, err := s.EnsureUser("u", "p"); err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	return NewAuth(s)
}

func TestAuthLoginAndRequire(t *testing.T) {
	a := newAuth(t)

	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"username":"u","password":"p"}`))
	rec := httptest.NewRecorder()
	a.Login(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login should set a cookie")
	}
	s, err := a.parse(cookies[0].Value)
	if err != nil {
		t.Fatalf("issued token should parse: %v", err)
	}
	if s.Username != "u" || s.Name != "u" || s.Role != RoleAdmin || s.Mode != AuthModeLocal {
		t.Fatalf("local login session = %+v", s)
	}

	protected := a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if usernameFrom(r.Context()) != "u" {
			t.Errorf("username = %q", usernameFrom(r.Context()))
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	req = httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("protected status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing cookie status = %d", rec.Code)
	}
}

func TestSessionIncludesRoleModeAndExpiry(t *testing.T) {
	a := newAuth(t)
	token, err := a.issue("alice", "Alice", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.parse(token)
	if err != nil {
		t.Fatal(err)
	}
	if s.Username != "alice" || s.Name != "Alice" || s.Role != RoleAdmin || s.Mode != AuthModeLocal || time.Until(s.ExpiresAt) < time.Hour {
		t.Fatalf("session = %+v", s)
	}
}

func TestSessionRejectsWrongModeOrRole(t *testing.T) {
	a := newAuth(t)
	if err := a.SetMode(AuthModeOIDC); err != nil {
		t.Fatal(err)
	}
	// token issued for local mode must be rejected after switching to oidc
	aLocal := newAuth(t)
	token, _ := aLocal.issue("alice", "Alice", RoleAdmin)
	if _, err := a.parse(token); err == nil {
		t.Fatal("local-mode token accepted in oidc mode")
	}
	if err := aLocal.SetMode(AuthModeOIDC); err != nil {
		t.Fatal(err)
	}
	if _, err := aLocal.parse(token); err == nil {
		t.Fatal("local-mode token accepted in oidc mode with same secret")
	}
	if err := aLocal.SetMode(AuthModeLocal); err != nil {
		t.Fatal(err)
	}
	// unknown role token must be rejected
	bad, _ := aLocal.issue("bob", "Bob", Role("superuser"))
	if _, err := aLocal.parse(bad); err == nil {
		t.Fatal("unknown role accepted")
	}
}

func TestSetModeAndRoleValidation(t *testing.T) {
	a := newAuth(t)
	if a.Mode() != AuthModeLocal {
		t.Fatalf("default mode = %q", a.Mode())
	}
	if err := a.SetMode("bogus"); err == nil {
		t.Fatal("unknown mode accepted")
	}
	if a.Mode() != AuthModeLocal {
		t.Fatalf("mode changed after invalid SetMode: %q", a.Mode())
	}
	if err := a.SetMode(AuthModeOIDC); err != nil {
		t.Fatal(err)
	}
	if a.Mode() != AuthModeOIDC {
		t.Fatalf("mode = %q", a.Mode())
	}
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"admin", true},
		{"operator", true},
		{"viewer", true},
		{"superuser", false},
		{"", false},
	} {
		role, ok := parseRole(tc.in)
		if ok != tc.want || Role(tc.in).Valid() != tc.want {
			t.Fatalf("parseRole(%q) = %q, %v; Valid = %v", tc.in, role, ok, Role(tc.in).Valid())
		}
	}
}

func TestRequireRole(t *testing.T) {
	a := newAuth(t)
	viewer := a.RequireRole(RoleViewer, RoleOperator, RoleAdmin)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if roleFrom(r.Context()) != RoleViewer {
			t.Errorf("roleFrom = %q, want %q", roleFrom(r.Context()), RoleViewer)
		}
		w.WriteHeader(204)
	}))
	readsViewer, _ := a.issue("v", "Viewer", RoleViewer)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: readsViewer})
	rec := httptest.NewRecorder()
	viewer.ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Fatalf("viewer read status = %d", rec.Code)
	}

	opsOnly := a.RequireRole(RoleOperator, RoleAdmin)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	rec = httptest.NewRecorder()
	opsOnly.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer write status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	opsOnly.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing session status = %d", rec.Code)
	}
}

func TestAuthMeReturnsSessionFields(t *testing.T) {
	a := newAuth(t)
	token, err := a.issue("alice", "Alice", RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
	rec := httptest.NewRecorder()
	a.Require(http.HandlerFunc(a.Me)).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("me status = %d", rec.Code)
	}
	var got map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["username"] != "alice" || got["name"] != "Alice" || got["role"] != "operator" || got["mode"] != AuthModeLocal {
		t.Fatalf("me = %v", got)
	}
	if maintenance, ok := got["maintenance"].(bool); !ok || maintenance {
		t.Fatalf("me maintenance = %v, want false", got["maintenance"])
	}
}

func TestAuthRejectsBadCredentials(t *testing.T) {
	a := newAuth(t)
	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"username":"u","password":"bad"}`))
	rec := httptest.NewRecorder()
	a.Login(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("failed login must not set a cookie")
	}
}

func TestAuthRateLimit(t *testing.T) {
	a := newAuth(t)
	a.maxFailures = 2
	a.window = 200 * time.Millisecond
	login := func(password string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"username":"u","password":"`+password+`"}`))
		rec := httptest.NewRecorder()
		a.Login(rec, req)
		return rec.Code
	}

	if code := login("bad"); code != http.StatusUnauthorized {
		t.Fatalf("first failure status = %d", code)
	}
	if code := login("bad"); code != http.StatusUnauthorized {
		t.Fatalf("second failure status = %d", code)
	}
	if code := login("bad"); code != http.StatusTooManyRequests {
		t.Fatalf("blocked status = %d", code)
	}
	time.Sleep(250 * time.Millisecond)
	if code := login("p"); code != http.StatusOK {
		t.Fatalf("after window status = %d", code)
	}
}

func TestAuthAttemptsPersistAcrossRestart(t *testing.T) {
	a := newAuth(t)
	a.maxFailures = 2
	a.window = time.Minute
	a.fail("192.0.2.1")
	a.fail("192.0.2.1")

	restarted := NewAuth(a.store)
	restarted.maxFailures = 2
	if allowed, _ := restarted.allow("192.0.2.1"); allowed {
		t.Fatal("rate limit should survive a restart")
	}
}

func TestAuthClientIPHonorsProxyOnlyWhenTrusted(t *testing.T) {
	a := newAuth(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.Header.Set("CF-Connecting-IP", "198.51.100.7")
	if got := a.clientIP(req); got != "192.0.2.1" {
		t.Fatalf("untrusted proxy ip = %q", got)
	}

	a.SetTrustProxy(true)
	if got := a.clientIP(req); got != "198.51.100.7" {
		t.Fatalf("trusted CF ip = %q", got)
	}
	req.Header.Del("CF-Connecting-IP")
	req.Header.Set("X-Real-IP", "203.0.113.9")
	if got := a.clientIP(req); got != "203.0.113.9" {
		t.Fatalf("trusted X-Real-IP = %q", got)
	}
	req.Header.Del("X-Real-IP")
	req.Header.Set("X-Forwarded-For", "192.0.2.50, 10.0.0.1")
	if got := a.clientIP(req); got != "192.0.2.50" {
		t.Fatalf("trusted X-Forwarded-For = %q", got)
	}
}

func TestAuthChangePassword(t *testing.T) {
	a := newAuth(t)
	req := httptest.NewRequest(http.MethodPost, "/api/password", strings.NewReader(`{"current_password":"wrong","new_password":"newpass123"}`))
	req = req.WithContext(context.WithValue(req.Context(), userKey, Session{Username: "u", Name: "u", Role: RoleAdmin, Mode: AuthModeLocal}))
	rec := httptest.NewRecorder()
	a.ChangePassword(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current status = %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/password", strings.NewReader(`{"current_password":"p","new_password":"newpass123"}`))
	req = req.WithContext(context.WithValue(req.Context(), userKey, Session{Username: "u", Name: "u", Role: RoleAdmin, Mode: AuthModeLocal}))
	rec = httptest.NewRecorder()
	a.ChangePassword(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("change status = %d", rec.Code)
	}
	if !a.store.CheckUser("u", "newpass123") {
		t.Fatal("new password should be active")
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Fatal("password change should clear the cookie")
	}
}

func TestAuthOIDCModeDisablesLocalLoginAndPassword(t *testing.T) {
	a := newAuth(t)
	if err := a.SetMode(AuthModeOIDC); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"username":"u","password":"p"}`))
	rec := httptest.NewRecorder()
	a.Login(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("oidc local login status = %d", rec.Code)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("disabled login must not set a cookie")
	}

	req = httptest.NewRequest(http.MethodPost, "/api/password", strings.NewReader(`{"current_password":"p","new_password":"newpass123"}`))
	req = req.WithContext(context.WithValue(req.Context(), userKey, Session{Username: "u", Name: "u", Role: RoleAdmin, Mode: AuthModeOIDC}))
	rec = httptest.NewRecorder()
	a.ChangePassword(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("oidc password change status = %d", rec.Code)
	}
	if !a.store.CheckUser("u", "p") {
		t.Fatal("password must not change in oidc mode")
	}
}
