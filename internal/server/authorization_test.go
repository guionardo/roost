package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/guionardo/roost/internal/protocol"
)

func withSession(req *http.Request, username string, role Role) *http.Request {
	session := Session{Username: username, Name: username, Role: role, Mode: AuthModeLocal}
	return req.WithContext(context.WithValue(req.Context(), userKey, session))
}

type authTestServer struct {
	srv       *Server
	machineID string
}

func newAuthTestServer(t *testing.T) authTestServer {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	if _, err := store.SetTerminalAllowed(m.ID, true); err != nil {
		t.Fatalf("SetTerminalAllowed: %v", err)
	}
	if _, err := store.SetFileTransferAllowed(m.ID, true); err != nil {
		t.Fatalf("SetFileTransferAllowed: %v", err)
	}
	srv := New(store)
	setMachineState(srv.Hub, m.ID, true, protocol.Metrics{})
	return authTestServer{srv: srv, machineID: m.ID}
}

func sessionCookie(t *testing.T, srv *Server, username string, role Role) *http.Cookie {
	t.Helper()
	token, err := srv.Auth.issue(username, username, role)
	if err != nil {
		t.Fatalf("issue session: %v", err)
	}
	return &http.Cookie{Name: cookieName, Value: token}
}

func serveWithSession(srv *Server, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestRouteAuthorizationMatrix(t *testing.T) {
	routes := []struct {
		name          string
		method        string
		path          string
		body          string
		viewerAllowed bool
	}{
		{name: "me", method: http.MethodGet, path: "/api/me", viewerAllowed: true},
		{name: "server stats", method: http.MethodGet, path: "/api/server", viewerAllowed: true},
		{name: "live ws", method: http.MethodGet, path: "/api/ws", viewerAllowed: true},
		{name: "machines list", method: http.MethodGet, path: "/api/machines", viewerAllowed: true},
		{name: "machine detail", method: http.MethodGet, path: "/api/machines/{id}", viewerAllowed: true},
		{name: "processes", method: http.MethodGet, path: "/api/machines/{id}/processes", viewerAllowed: true},
		{name: "logs", method: http.MethodGet, path: "/api/machines/{id}/logs", viewerAllowed: true},
		{name: "create machine", method: http.MethodPost, path: "/api/machines", body: `{"name":"new-box"}`},
		{name: "delete machine", method: http.MethodDelete, path: "/api/machines/{id}"},
		{name: "patch machine", method: http.MethodPatch, path: "/api/machines/{id}", body: `{"terminal_allowed":true}`},
		{name: "set server url", method: http.MethodPut, path: "/api/machines/{id}/server-url", body: `{"url":"https://example.com"}`},
		{name: "regenerate token", method: http.MethodPost, path: "/api/machines/{id}/token"},
		{name: "update machine", method: http.MethodPost, path: "/api/machines/{id}/update"},
		{name: "update agents", method: http.MethodPost, path: "/api/agents/update"},
		{name: "terminal ws", method: http.MethodGet, path: "/api/machines/{id}/terminal"},
		{name: "terminal close", method: http.MethodPost, path: "/api/machines/{id}/terminal/close", body: `{"token":"x"}`},
		{name: "files list", method: http.MethodGet, path: "/api/machines/{id}/files"},
		{name: "file stat", method: http.MethodGet, path: "/api/machines/{id}/files/stat?path=x"},
		{name: "file download", method: http.MethodGet, path: "/api/machines/{id}/files/download?path=x"},
		{name: "file upload", method: http.MethodPut, path: "/api/machines/{id}/files/upload?dir=x&name=a", body: `hello`},
		{name: "file roots get", method: http.MethodGet, path: "/api/machines/{id}/files/roots"},
		{name: "file roots set", method: http.MethodPut, path: "/api/machines/{id}/files/roots", body: `{"roots":["/x"]}`},
	}

	for _, route := range routes {
		path := strings.ReplaceAll(route.path, "{id}", "machine-id")
		t.Run(route.name, func(t *testing.T) {
			for _, role := range []Role{RoleViewer, RoleOperator, RoleAdmin} {
				t.Run(string(role), func(t *testing.T) {
					env := newAuthTestServer(t)
					path := strings.ReplaceAll(path, "machine-id", env.machineID)
					cookie := sessionCookie(t, env.srv, string(role), role)
					rec := serveWithSession(env.srv, route.method, path, route.body, cookie)
					allowed := route.viewerAllowed || role != RoleViewer
					if allowed {
						if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
							t.Fatalf("%s %s as %s = %d, want allowed; body=%s", route.method, path, role, rec.Code, rec.Body.String())
						}
						if strings.HasSuffix(route.path, "/terminal") && rec.Code != http.StatusBadRequest {
							t.Fatalf("terminal as %s = %d, want 400 upgrade rejection; body=%s", role, rec.Code, rec.Body.String())
						}
					} else if rec.Code != http.StatusForbidden {
						t.Fatalf("%s %s as %s = %d, want 403; body=%s", route.method, path, role, rec.Code, rec.Body.String())
					}
				})
			}
			t.Run("unauthenticated", func(t *testing.T) {
				env := newAuthTestServer(t)
				path := strings.ReplaceAll(path, "machine-id", env.machineID)
				rec := serveWithSession(env.srv, route.method, path, route.body, nil)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s unauthenticated = %d, want 401; body=%s", route.method, path, rec.Code, rec.Body.String())
				}
			})
		})
	}
}

func TestRouteAuthorizationPasswordAndLoginModes(t *testing.T) {
	t.Run("local admin password change allowed", func(t *testing.T) {
		store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnsureUser("u", "p"); err != nil {
			t.Fatal(err)
		}
		srv := New(store)
		cookie := sessionCookie(t, srv, "u", RoleAdmin)
		rec := serveWithSession(srv, http.MethodPost, "/api/password", `{"current_password":"p","new_password":"newpass123"}`, cookie)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("local admin password change = %d, want 204; body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("local non-admin password change forbidden", func(t *testing.T) {
		env := newAuthTestServer(t)
		for _, role := range []Role{RoleViewer, RoleOperator} {
			cookie := sessionCookie(t, env.srv, string(role), role)
			rec := serveWithSession(env.srv, http.MethodPost, "/api/password", `{"current_password":"p","new_password":"newpass123"}`, cookie)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("local password change as %s = %d, want 403; body=%s", role, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("unauthenticated password change rejected", func(t *testing.T) {
		env := newAuthTestServer(t)
		rec := serveWithSession(env.srv, http.MethodPost, "/api/password", `{"current_password":"p","new_password":"newpass123"}`, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated password change = %d, want 401", rec.Code)
		}
	})

	t.Run("oidc mode disables local password and login", func(t *testing.T) {
		store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnsureUser("u", "p"); err != nil {
			t.Fatal(err)
		}
		srv := New(store)
		if err := srv.Auth.SetMode(AuthModeOIDC); err != nil {
			t.Fatal(err)
		}
		admin := sessionCookie(t, srv, "u", RoleAdmin)
		rec := serveWithSession(srv, http.MethodPost, "/api/password", `{"current_password":"p","new_password":"newpass123"}`, admin)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("oidc admin password change = %d, want 404; body=%s", rec.Code, rec.Body.String())
		}
		if !store.CheckUser("u", "p") {
			t.Fatal("password changed in oidc mode")
		}

		viewer := sessionCookie(t, srv, "v", RoleViewer)
		rec = serveWithSession(srv, http.MethodPost, "/api/password", `{"current_password":"p","new_password":"newpass123"}`, viewer)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("oidc viewer password change = %d, want 403; body=%s", rec.Code, rec.Body.String())
		}

		rec = serveWithSession(srv, http.MethodPost, "/api/login", `{"username":"u","password":"p"}`, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("oidc local login = %d, want 404; body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("local login remains available", func(t *testing.T) {
		store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnsureUser("u", "p"); err != nil {
			t.Fatal(err)
		}
		srv := New(store)
		rec := serveWithSession(srv, http.MethodPost, "/api/login", `{"username":"u","password":"p"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("local login = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestViewerTerminalForbiddenBeforeMachineLookup(t *testing.T) {
	env := newAuthTestServer(t)
	cookie := sessionCookie(t, env.srv, "viewer", RoleViewer)
	rec := serveWithSession(env.srv, http.MethodGet, "/api/machines/missing/terminal", "", cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer terminal on missing machine = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
}

func TestPublicRoutesRemainUnauthenticated(t *testing.T) {
	env := newAuthTestServer(t)
	for _, tc := range []struct {
		path       string
		wantStatus int
	}{
		{path: "/healthz", wantStatus: http.StatusOK},
		{path: "/api/auth/config", wantStatus: http.StatusOK},
		{path: "/", wantStatus: http.StatusOK},
		{path: "/download/agent/manifest.json", wantStatus: http.StatusNotFound},
		{path: "/agent/ws", wantStatus: http.StatusUnauthorized},
	} {
		rec := serveWithSession(env.srv, http.MethodGet, tc.path, "", nil)
		if rec.Code != tc.wantStatus {
			t.Fatalf("GET %s unauthenticated = %d, want %d; body=%s", tc.path, rec.Code, tc.wantStatus, rec.Body.String())
		}
	}
}

func TestWithSessionHelper(t *testing.T) {
	env := newAuthTestServer(t)
	req := withSession(httptest.NewRequest(http.MethodGet, "/api/me", nil), "alice", RoleOperator)
	rec := httptest.NewRecorder()
	env.srv.Auth.Me(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("me status = %d", rec.Code)
	}
	var got map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["username"] != "alice" || got["role"] != string(RoleOperator) {
		t.Fatalf("me = %v", got)
	}
	if maintenance, ok := got["maintenance"].(bool); !ok || maintenance {
		t.Fatalf("me maintenance = %v, want false", got["maintenance"])
	}
}
