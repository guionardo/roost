package server

import (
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
	if _, err := a.parse(cookies[0].Value); err != nil {
		t.Fatalf("issued token should parse: %v", err)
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
	a.window = 60 * time.Millisecond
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
	time.Sleep(70 * time.Millisecond)
	if code := login("p"); code != http.StatusOK {
		t.Fatalf("after window status = %d", code)
	}
}
