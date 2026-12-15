# OIDC Authentication, Roles and Maintenance Mode Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add explicit `local` single-admin or `oidc` authentication with fixed `admin`/`operator`/`viewer` roles, a global admin-only maintenance mode, session-expiring WebSockets, and public-internet hardening to Roost.

**Architecture:** `Auth` owns the configured auth mode and issues the existing signed session cookie with added `role`, `auth_mode`, and `exp` claims. Local mode behaves as today with the single admin as `admin`; OIDC mode performs Authorization Code + PKCE via `go-oidc`/`x/oauth2`, maps provider claims to a fixed role (denying unmapped users), and issues the same Roost session cookie. Route middleware enforces role/maintenance checks on every API and WebSocket, and a small connection registry closes non-admin sockets on maintenance and all sockets at session expiry. Static dashboard JS reads `/api/auth/config` and `/api/me` to render local vs SSO login and hide actions by role.

**Tech Stack:** Go 1.27.5, existing `golang-jwt/jwt/v5`, new `github.com/coreos/go-oidc/v3` + `golang.org/x/oauth2`, `gorilla/websocket`, plain embedded JS/CSS dashboard.

**Spec:** `docs/superpowers/specs/2026-12-15-oidc-roles-auth-design.md`

## Global Constraints

- No cgo; Linux ARMv7 server build stays clean; server RSS < 50 MB with ~20 machines.
- No disk writes on hot paths; control store remains one atomic JSON file (0600); maintenance flag persists there.
- Local mode must remain backward compatible: current single admin user, login, password change, and dashboard flow keep working.
- Auth mode is explicit: `local` or `oidc`; no mixed login. Unmapped OIDC roles are denied; no default role.
- Roles: `admin` and `operator` have identical Roost machine permissions; `viewer` is read-only; role enforcement is server-side on every protected HTTP and WebSocket route.
- Maintenance mode blocks all non-admin access (HTTP and WebSockets, including already-open sockets) and persists across restart; admins keep access.
- Terminal and `/api/ws` WebSockets close at session expiry; closing a terminal socket triggers the existing `term_close` cleanup on the agent.
- OIDC client secret comes from env/secret file, never required in argv; no tokens/secrets in logs.
- `make check` must stay green (fmt, go fix, vet, tests, golangci-lint with modernize, govulncheck).

## Review Focus

1. **Authorization bypass on any route:** viewer must get 403 on every mutating machine route and terminal WebSocket; missing/invalid role or wrong auth-mode token must be rejected (401/403). Covered by route matrix tests in Task 3.
2. **OIDC flow validation:** state, nonce, PKCE verifier/S256, ID-token signature/issuer/audience/expiry must all be verified; replay/mismatch fails closed with no session cookie. Covered by fake-provider tests in Task 2.
3. **Maintenance mode immediate revocation:** enabling maintenance must block new non-admin requests/logins and close already-open non-admin terminal/live WebSockets (agent gets `term_close`); admin stays functional; toggle persists. Covered by Task 4 tests.
4. **Session expiry on long-lived sockets:** an expired session must close `/api/ws` and terminal sockets; a valid session stays open. Covered by Task 4 tests.
5. **Cross-site/public exposure:** cross-origin state changes and WebSocket upgrades must be rejected; security headers/CSP present; auth endpoints throttled; no secret logged. Covered by Task 5 tests.

---

### Task 1: Session roles, auth modes and local-mode compatibility

**Files:**
- Modify: `internal/server/auth.go`
- Create: `internal/server/roles.go`
- Modify: `internal/server/auth_test.go`
- Modify: `internal/server/store.go` only if `User` fields/docs need a role comment (local user stays role-implicit admin)

**Interfaces:**
- Consumes: existing `Store`, `jwt`, `Auth` config.
- Produces:
  - `type Role string`; constants `RoleAdmin="admin"`, `RoleOperator="operator"`, `RoleViewer="viewer"`; `func (r Role) Valid() bool`
  - `const AuthModeLocal = "local"`, `AuthModeOIDC = "oidc"`
  - `type Session struct { Username string; Name string; Role Role; Mode string; ExpiresAt time.Time }`
  - `func sessionFrom(ctx context.Context) (Session, bool)`; `func roleFrom(ctx context.Context) Role`
  - `func (a *Auth) SetMode(mode string) error`; `func (a *Auth) Mode() string`
  - `func (a *Auth) Require(next http.Handler) http.Handler` (sets `Session` in context; rejects wrong mode/role/invalid token)
  - `func (a *Auth) RequireRole(roles ...Role) func(http.Handler) http.Handler` (authenticates then requires role; returns 401/403 JSON)
  - `func (a *Auth) issue(username, name string, role Role) (string, error)` and `func (a *Auth) parse(token string) (Session, error)` (updated internal signatures; tests call these)
  - `usernameFrom(ctx)` remains, reading `Session.Username`.

- [ ] **Step 1: Write failing tests**

In `internal/server/auth_test.go`, update existing tests to the new `parse` return type (`Session`) and add:
```go
func TestSessionIncludesRoleModeAndExpiry(t *testing.T) {
	a := newAuth(t)
	token, err := a.issue("alice", "Alice", RoleAdmin)
	if err != nil { t.Fatal(err) }
	s, err := a.parse(token)
	if err != nil { t.Fatal(err) }
	if s.Username != "alice" || s.Name != "Alice" || s.Role != RoleAdmin || s.Mode != AuthModeLocal || time.Until(s.ExpiresAt) < time.Hour {
		t.Fatalf("session = %+v", s)
	}
}

func TestSessionRejectsWrongModeOrRole(t *testing.T) {
	a := newAuth(t)
	if err := a.SetMode(AuthModeOIDC); err != nil { t.Fatal(err) }
	// token issued for local mode must be rejected after switching to oidc
	aLocal := newAuth(t)
	token, _ := aLocal.issue("alice", "Alice", RoleAdmin)
	if _, err := a.parse(token); err == nil {
		t.Fatal("local-mode token accepted in oidc mode")
	}
	// unknown role token must be rejected
	bad, _ := aLocal.issue("bob", "Bob", Role("superuser"))
	if _, err := aLocal.parse(bad); err == nil {
		t.Fatal("unknown role accepted")
	}
}

func TestRequireRole(t *testing.T) {
	a := newAuth(t)
	viewer := a.RequireRole(RoleViewer, RoleOperator, RoleAdmin)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	readsViewer, _ := a.issue("v", "Viewer", RoleViewer)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: readsViewer})
	rec := httptest.NewRecorder()
	viewer.ServeHTTP(rec, req)
	if rec.Code != 204 { t.Fatalf("viewer read status = %d", rec.Code) }

	opsOnly := a.RequireRole(RoleOperator, RoleAdmin)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	rec = httptest.NewRecorder()
	opsOnly.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden { t.Fatalf("viewer write status = %d", rec.Code) }
}
```
Also assert `Auth.Login` in local mode issues role admin/mode local and `Auth.ChangePassword` still succeeds in local mode.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/server -run 'TestSession|TestRequireRole|TestAuthLoginAndRequire' -v`
Expected: compilation failures for missing types/functions, or failures on old behavior.

- [ ] **Step 3: Implement roles/session claims and mode-aware Auth**

- Create `internal/server/roles.go` with `Role`, constants, `Valid()`, and `parseRole(string) (Role, bool)`.
- `Auth` gains `mode string` defaulting to `AuthModeLocal`; validate `SetMode` accepts only local/oidc.
- JWT claims struct embeds `jwt.RegisteredClaims` and adds `Name string json:"name"`, `Role Role json:"role"`, and `Mode string json:"auth_mode"`; `issue` sets subject, name, issued/expiry based on `a.ttl`, role, mode; `parse` verifies HS256, subject non-empty, `Role.Valid()`, `Mode == a.mode`, returns `Session{Username, Name, Role, Mode, ExpiresAt}`.
- Context stores `Session`; keep `usernameFrom(ctx)` helper for existing handlers.
- `Require` parses cookie into `Session`, puts it in context, rejects invalid.
- `RequireRole(roles...)` performs the same auth parse, then checks role membership; missing/invalid session → 401, valid session with wrong role → 403 JSON `{"error":"forbidden"}`.
- Local `Login` checks `a.mode == AuthModeLocal` (otherwise 404/405 JSON error), issues `RoleAdmin` token with name = username; `ChangePassword` rejects in OIDC mode; `Me` returns `{"username":..., "name":..., "role":..., "mode":...}` once Task 2 adds auth config.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/server -v`
Expected: PASS (all existing auth/store tests updated and new ones pass).

- [ ] **Step 5: Commit**

```bash
git add internal/server/auth.go internal/server/roles.go internal/server/auth_test.go
git commit -m "feat(auth): add session roles and explicit auth mode"
```

---

### Task 2: OIDC provider integration, login flow and public auth config

**Files:**
- Modify: `go.mod`, `go.sum` (add `github.com/coreos/go-oidc/v3` and `golang.org/x/oauth2`)
- Create: `internal/server/oidc.go`
- Create: `internal/server/oidc_test.go`
- Modify: `internal/server/auth.go` (OIDC fields/methods shared with Task 1)
- Modify: `internal/server/server.go` (register `/auth/login`, `/auth/callback`, `GET /api/auth/config`)

**Interfaces:**
- Consumes: `Role`, `Session`, `AuthModeOIDC`, `Auth.issue`, cookie helpers from Task 1.
- Produces:
  - `type OIDCConfig struct { Issuer, ClientID, ClientSecret, RedirectURL, ProviderName, RoleClaim string; RoleMap map[string]Role }`
  - `func (c OIDCConfig) Validate() error`
  - `func (a *Auth) EnableOIDC(ctx context.Context, cfg OIDCConfig) error`
  - `func (a *Auth) AuthConfig(w http.ResponseWriter, r *http.Request)` (public JSON `{"mode":"local"}` or `{"mode":"oidc","provider":"<name>"}`)
  - `func (a *Auth) OIDCLogin(w http.ResponseWriter, r *http.Request)` and `func (a *Auth) OIDCCallback(w http.ResponseWriter, r *http.Request)`
  - `func resolveRole(claims map[string]any, claimPath string, roleMap map[string]Role) (Role, bool)`
  - `func claimValues(claims map[string]any, dotPath string) []string`

- [ ] **Step 1: Add dependencies**

Run:
```bash
go get github.com/coreos/go-oidc/v3@latest golang.org/x/oauth2@latest
go mod tidy
```
Expected: server dependencies added; no cgo; `go build ./...` still compiles.

- [ ] **Step 2: Write failing tests**

Create `internal/server/oidc_test.go` with:
- `TestResolveRole`: table covering `realm_access.roles` array (`["roost-admin","x"]` → admin), `groups` string, dotted `resource_access.roost.roles`, identity map, custom map, multiple roles choosing highest (`viewer` + `admin` → admin), unknown/missing → `ok=false`.
- `TestOIDCConfigValidate`: missing issuer/client/redirect rejected; non-HTTPS issuer rejected except loopback; role map values must be valid roles.
- Fake OIDC provider helper using `httptest.NewServer` serving discovery (`/.well-known/openid-configuration` with issuer, authorization/token/jwks endpoints), JWKS, and token endpoint returning a signed RS256 ID token with claims (`sub`, `email`, `preferred_username`, `realm_access.roles`, `nonce`, `aud`, `iss`, `exp`). Use generated RSA key + `github.com/go-jose/go-jose/v4` (transitively available) or standard crypto to expose JWKS.
- `TestOIDCLoginAndCallbackSuccess`: call `OIDCLogin` → expect 302 redirect containing state/nonce/challenge and auth cookies; construct callback with matching state/code; fake token endpoint receives `code_verifier`; expect session cookie set with mode oidc/role admin/username; `/api/me` returns role.
- `TestOIDCCallbackRejects`: state mismatch, nonce mismatch, wrong audience, expired token, wrong issuer, and unmapped role each → 4xx/403 and no session cookie.
- `TestAuthConfig`: local returns `{"mode":"local"}`; OIDC returns provider name.

- [ ] **Step 3: Run tests to verify they fail**

Run: `go test ./internal/server -run 'TestResolveRole|TestOIDC|TestAuthConfig' -v`
Expected: FAIL/compile errors for missing OIDC implementation.

- [ ] **Step 4: Implement OIDC login flow**

- `OIDCConfig.Validate`: require issuer, client id, redirect URL (HTTPS, or loopback HTTP for dev), provider name default `SSO`, role claim default `realm_access.roles`, non-empty role map with only `RoleAdmin/RoleOperator/RoleViewer` values; default identity map.
- `EnableOIDC`: fetch discovery via `oidc.NewProvider(ctx, issuer)`, build `oauth2.Config` with scopes `openid profile email` and redirect URL, build ID-token verifier for client ID, store runtime state; call `SetMode(AuthModeOIDC)`.
- `claimValues`: walk dotted path through `map[string]any`; accept string or `[]any` of strings; return all string values.
- `resolveRole`: collect mapped roles for values present in claim map; choose highest privilege `admin > operator > viewer`; return false if none.
- `OIDCLogin`: generate random state/nonce/PKCE verifier, store them in short-lived cookies (`Path: "/auth"`, `HttpOnly`, `SameSite=Lax`, `Secure: a.requestIsHTTPS(r)`, `MaxAge: 600`), redirect to provider `AuthCodeURL` with nonce and S256 PKCE.
- `OIDCCallback`: check cookies vs query state; exchange code with PKCE verifier; verify ID token (signature, issuer, audience, expiry, nonce claim); extract claims via `IDToken.Claims(&map[string]any)`; resolve role; deny with 403 HTML/message and no session cookie when no role; pick username from `preferred_username` → `email` → `sub`, display name from `name` → username; clear temporary cookies; issue `Auth.issue(username, name, role)` session cookie with `requestIsHTTPS` Secure flag; redirect to `/`.
- Register routes in `Server.routes`: public `GET /api/auth/config`, `GET /auth/login`, `GET /auth/callback`; local `POST /api/login` stays but returns 404 when mode is OIDC.
- Make sure `Auth.Me` and `AuthConfig` do not leak client secret or internal config.

- [ ] **Step 5: Run tests and cross-build**

Run:
```bash
go test ./internal/server -v
go build ./...
GOOS=linux GOARCH=arm GOARM=7 go build ./cmd/server
```
Expected: all tests pass and cross-build succeeds.

- [ ] **Step 6: Commit**

```bash
git add go.mod go.sum internal/server/oidc.go internal/server/oidc_test.go internal/server/auth.go internal/server/server.go
git commit -m "feat(auth): add OIDC login flow and role mapping"
```

---

### Task 3: Server-side role enforcement on every API and WebSocket route

**Files:**
- Modify: `internal/server/server.go`
- Modify: `internal/server/auth.go` (if `RequireRole` helpers need route convenience)
- Create: `internal/server/authorization_test.go`
- Modify: `internal/server/server_test.go` (existing tests that call handlers directly may need auth context helpers)

**Interfaces:**
- Consumes: `RoleAdmin`, `RoleOperator`, `RoleViewer`, `Auth.RequireRole`, `Session` context from Tasks 1–2.
- Produces: role-protected route table in `Server.routes`; test helper `withSession(req *http.Request, username string, role Role) *http.Request` (test-only).

- [ ] **Step 1: Write failing authorization tests**

Create `internal/server/authorization_test.go` with a fake store/machine setup and table of requests against `srv.ServeHTTP` with signed cookies for viewer, operator, admin, no cookie, and wrong role:
- viewer: allowed `GET /api/me`, `/api/server`, `/api/machines`, `/api/machines/{id}`, `/api/machines/{id}/processes`, `/api/machines/{id}/logs`; forbidden 403 for `POST /api/machines`, `DELETE /api/machines/{id}`, `PATCH /api/machines/{id}`, `POST /api/machines/{id}/token`, `POST /api/machines/{id}/update`, `POST /api/agents/update`, `GET /api/machines/{id}/terminal` (must return 403 before upgrade/machine checks).
- operator and admin: allowed those mutating routes (for terminal, set terminal allowed + online fake so response is not 403; test handler authorization separately or ready-upgrade with bad method? use `httptest` request before upgrade and assert status != 403/401).
- unauthenticated: 401 on all protected routes including `/api/ws` and terminal.
- local mode: `POST /api/password` allowed for local admin, denied when mode is `oidc`; `POST /api/login` denied in oidc mode.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/server -run 'TestRouteAuthorization' -v`
Expected: FAIL because routes currently use only `Auth.Require` and allow any authenticated user.

- [ ] **Step 3: Apply role middleware to routes**

- Read/status endpoints (`/api/me`, `/api/server`, `/api/ws`, `/api/machines` GET, machine GET/processes/logs) require any valid role (`RoleViewer, RoleOperator, RoleAdmin`).
- Machine mutations + token/update/agents-update + `PATCH` + terminal require `RoleOperator, RoleAdmin`.
- `POST /api/machines` handler currently handles both GET/POST on same path via method check: split route registration or wrap method-aware middleware so GET allows viewer and POST requires operator/admin; verify with tests.
- `POST /api/password` requires local mode and admin; return 404/403 under OIDC.
- Keep `/healthz`, `/download/*`, `/agent/ws`, static assets public; `/metrics` separate unchanged.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/server -v`
Expected: PASS; ensure existing handler unit tests that bypass ServeHTTP still pass (they don't depend on auth context unless they read username; update with `withSession` where needed).

- [ ] **Step 5: Commit**

```bash
git add internal/server/server.go internal/server/auth.go internal/server/authorization_test.go internal/server/server_test.go
git commit -m "feat(auth): enforce roles on API and WebSocket routes"
```

---

### Task 4: Maintenance mode, live connection registry and WebSocket expiry

**Files:**
- Modify: `internal/server/store.go`
- Modify: `internal/server/auth.go`
- Modify: `internal/server/server.go`
- Create: `internal/server/conn_registry.go`
- Create: `internal/server/maintenance_test.go`
- Modify: `internal/server/server_test.go` (if needed for websocket harness)

**Interfaces:**
- Consumes: `Session` context with `Role` and `ExpiresAt` from Task 1; `Session.Username`.
- Produces:
  - `func (s *Store) Maintenance() bool`, `func (s *Store) SetMaintenance(enabled bool) error`
  - `type connEntry struct { username string; role Role; expires time.Time; close func() }`
  - `type connRegistry struct { ... }`; `func newConnRegistry() *connRegistry`; `func (r *connRegistry) Add(username string, role Role, expires time.Time, closeFn func()) (remove func())`; `func (r *connRegistry) CloseNonAdmin()`; `func (r *connRegistry) closeExpired(now time.Time)`; expiry timer auto-closes at `expires`.
  - `func (s *Server) handleMaintenance(w http.ResponseWriter, r *http.Request)` (`POST /api/maintenance`, admin only)
  - `Auth.Me` adds `"maintenance": bool`, `"mode": ...`; `AuthConfig` adds `"maintenance": bool` if helpful.

- [ ] **Step 1: Write failing tests**

In `internal/server/maintenance_test.go`:
- Store persistence: set maintenance true, close/reopen store, assert true; set false persists.
- Auth/maintenance middleware: with maintenance true, viewer/operator requests (read + POST + terminal pre-upgrade) return 503 JSON `{"error":"maintenance mode"}`; admin request returns normal; OIDC callback for non-admin during maintenance returns 503/no session cookie; `POST /api/maintenance` with viewer/operator returns 403, admin toggles true/false; `/api/me` reports maintenance state.
- Connection registry unit tests: add admin + operator + viewer entries with fake close functions; `CloseNonAdmin()` closes operator/viewer only (counts, not admin); `Add` with short expiry (e.g. 30ms) closes automatically at expiry and remove stops timer/unregisters idempotently.
- WebSocket behavior integration test: connect websocket client to `/api/ws` as viewer/operator and admin (use `httptest.NewServer(srv)` and `Accept` session cookie); enable maintenance via store/endpoint; assert non-admin sockets close and admin socket stays open/readable. For terminal: fake connected agent via `srv.Hub.Register` with a real websocket pair or existing hub test helper; open terminal as operator, toggle maintenance, assert browser terminal socket closes and fake agent receives `TypeTermClose` for the session; session expiry test (short `Auth.ttl` or test session exp) closes socket and sends `term_close`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/server -run 'TestMaintenance|TestConnRegistry|TestWebSocket' -v`
Expected: FAIL/compile errors for missing fields/methods.

- [ ] **Step 3: Implement store flag and auth checks**

- Add `Maintenance bool json:"maintenance,omitempty"` to `controlData`; implement getter/setter that sets `dirty=true` and calls `saveLocked()` (same pattern as `AddMachine`); add tests for persistence.
- In `Auth.Require`/`RequireRole`, after parsing session check maintenance: if `a.store.Maintenance() && session.Role != RoleAdmin` return HTTP 503 JSON `{"error":"maintenance mode"}` with `Retry-After` maybe omitted. Use same check in OIDC callback before issuing a non-admin session (503, no cookie).
- `Auth.Me` includes `maintenance` bool and `mode`/role; `AuthConfig` includes mode/provider (and maintenance if exposed).
- `handleMaintenance`: admin-only (route `RequireRole(RoleAdmin)`), decode `{"enabled":bool}` with `MaxBytesReader`, call `store.SetMaintenance`, if enabling call `s.closeNonAdminSockets()`, log `slog.Info("maintenance mode changed", "enabled", enabled, "by", usernameFrom(r.Context()))`, respond JSON `{"maintenance": enabled}`; add route.

- [ ] **Step 4: Implement connection registry and hook WebSockets**

- `connRegistry`: mutex-protected map of `*connEntry`; `Add` registers entry, schedules `time.AfterFunc(time.Until(expires), ...)` to remove and call `closeFn` (skip if already removed), returns remove function that stops timer and deletes; `CloseNonAdmin` iterates copies entries with role != admin, removes/stops timers/calls closeFn outside lock; `closeExpired(now)` optional helper for deterministic tests.
- `Server` owns a registry; `handleLiveWS`: after upgrade, get `Session` from context; register `conn.Close` with username/role/expiry, defer remove. `handleTerminal`: after upgrade, register `conn.Close` with session context; defer remove (closing browser conn makes existing read goroutine hit read error → `stop()` → `TypeTermClose` sent to agent). Ensure registry close does not deadlock with handler cleanup.
- `handleLiveWS` read loop currently only watches `conn.ReadMessage`; closing conn unblocks it; ensure all return paths unregister.
- Tests cover registry, maintenance-close, expiry-close and agent `TypeTermClose`.

- [ ] **Step 5: Run tests**

Run: `go test ./internal/server -v`
Expected: PASS (use `-race` for registry/ws tests if feasible).

- [ ] **Step 6: Commit**

```bash
git add internal/server/store.go internal/server/auth.go internal/server/server.go internal/server/conn_registry.go internal/server/maintenance_test.go internal/server/server_test.go
git commit -m "feat(auth): add maintenance mode and live socket expiry"
```

---

### Task 5: Public-exposure hardening middleware and auth throttling

**Files:**
- Create: `internal/server/security.go`
- Create: `internal/server/security_test.go`
- Modify: `internal/server/server.go` (wrap `ServeHTTP`, `upgrader.CheckOrigin`, pass public/redirect host)
- Modify: `internal/server/auth.go` (throttle OIDC endpoints, use shared limit keys; log failures without secrets)
- Modify: `internal/server/oidc.go` (log callback failures without tokens)

**Interfaces:**
- Consumes: `Server.Auth`, `Session`, `AuthConfig`/OIDC config redirect URL.
- Produces:
  - `func (s *Server) allowedOrigin(r *http.Request) bool`
  - `func securityHeaders(next http.Handler) http.Handler`
  - `func (s *Server) originGuard(next http.Handler) http.Handler`
  - `func (s *Server) ServeHTTP` wraps mux with headers + origin guard; `upgrader.CheckOrigin` uses `s.allowedOrigin`.

- [ ] **Step 1: Write failing tests**

In `internal/server/security_test.go`:
- `TestSecurityHeaders`: GET `/` and `/api/me` (with session) include `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, CSP containing `default-src 'self'` and `frame-ancestors 'none'`; `/api/` responses have `Cache-Control: no-store`.
- `TestOriginGuard`: POST `/api/machines` with `Origin: http://evil.example` and matching session cookie returns 403; `Origin` matching request host (e.g. `http://example.com` for Host `example.com`) passes auth/origin; GET requests with cross-origin Origin are not blocked by origin guard (read only) but WebSocket upgrade with mismatched Origin returns 403 before upgrade. Missing Origin allowed (CLI/agent).
- `TestOIDCEndpointThrottle`: call `GET /auth/login` (and invalid callback) 6 times from same IP; after max failures/attempts returns 429 with `Retry-After`; successful local login behavior unchanged.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/server -run 'TestSecurityHeaders|TestOriginGuard|TestOIDCEndpointThrottle' -v`
Expected: FAIL (headers/origin guard/throttle missing).

- [ ] **Step 3: Implement middleware**

- `securityHeaders`: set `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy`, CSP (e.g. `default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' ws: wss:; frame-ancestors 'none'; base-uri 'self'`), and `Cache-Control: no-store` for paths beginning `/api/` or `/auth/`; preserve WebSocket upgrade headers.
- `allowedOrigin(r)`: allow absent `Origin`; parse Origin URL and compare host (case-insensitive) to `r.Host` or configured OIDC redirect URL host/public host; reject malformed/different host.
- `originGuard`: for methods other than GET/HEAD/OPTIONS, if `Origin` present and not allowed return 403 JSON; apply to `/api/*` and `/auth/*` (not public download/health/agent WSS; agent WSS uses token, no browser cookies). Set `upgrader.CheckOrigin = s.allowedOrigin` for browser WS endpoints (`/api/ws`, terminal) and keep agent WSS allowed (agent clients may not send Origin; `allowedOrigin` allows absent).
- Throttle `/auth/login` and `/auth/callback` using `Auth` limiter with distinct per-IP keys (e.g. `oidc-login:<ip>`, `oidc-callback:<ip>`); limit 5/min, return 429 with `Retry-After`; call `fail` on invalid callback/state/token and `reset` after successful login. Log callback/denial reasons via `slog.Warn` without tokens/secrets, never log client secret or ID/access tokens.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/server -v`
Expected: PASS; `go vet ./...` clean.

- [ ] **Step 5: Commit**

```bash
git add internal/server/security.go internal/server/security_test.go internal/server/server.go internal/server/auth.go internal/server/oidc.go
git commit -m "feat(auth): harden origins, headers and OIDC throttling"
```

---

### Task 6: Dashboard login modes, role-aware UI and maintenance toggle

**Files:**
- Modify: `web/static/app.js`
- Modify: `web/static/styles.css`
- Modify: `web/static/index.html` if CSP/asset tags need adjustment (no inline scripts)
- Modify: `cmd/server/main.go` (flags/env wiring; see Task 2/7; can be done here if not earlier)

**Interfaces:**
- Consumes: `GET /api/auth/config` (`{mode, provider?, maintenance?}`), `/api/me` (`{username, name, role, mode, maintenance}`), `POST /api/maintenance` (`{enabled}`), OIDC `/auth/login`.
- Produces: JS `authConfig` state; `isOperator()`/`isViewer()` helpers from role; `MaintenanceError` handling; login UI variants; hidden controls for viewers; admin maintenance toggle/indicator.

- [ ] **Step 1: Wire server flags/config if not yet wired**

In `cmd/server/main.go`, add flags/env parsing:
- `-auth-mode` (`ROOST_AUTH_MODE`, default `local`)
- `-oidc-issuer` (`ROOST_OIDC_ISSUER`), `-oidc-client-id` (`ROOST_OIDC_CLIENT_ID`), `-oidc-redirect-url` (`ROOST_OIDC_REDIRECT_URL`), `-oidc-role-claim` (`ROOST_OIDC_ROLE_CLAIM`), `-oidc-role-map` (`ROOST_OIDC_ROLE_MAP`), `-oidc-provider-name` (`ROOST_OIDC_PROVIDER_NAME`)
- client secret from `ROOST_OIDC_CLIENT_SECRET` env or file via `-oidc-client-secret-file`; never required in argv; log error and exit on invalid config.
- In `oidc` mode skip local admin bootstrap/warn; call `srv.Auth.EnableOIDC(ctx, cfg)` before serving; local mode leaves existing behavior.
- Print effective auth mode at startup (no secrets).

- [ ] **Step 2: Implement dashboard changes**

In `web/static/app.js`:
- Add `api.authConfig = () => request("/api/auth/config")`, `api.maintenance = (enabled) => request("/api/maintenance", {method:"POST", body: JSON.stringify({enabled})})`; keep `/api/me`.
- Add global `authMode`, `providerName`, `currentUser` (`{username, name, role, mode, maintenance}`); helper `canManageMachines() => currentUser?.role === "operator" || currentUser?.role === "admin"`; `isAdmin() => currentUser?.role === "admin"`.
- `renderLogin`: fetch auth config; local renders existing form; OIDC hides password form and renders a link/button `<a class="primary" href="/auth/login">Sign in with {providerName}</a>`; show error text; if `?maintenance=1` show maintenance notice; keep `error` element.
- `route`/`startPolling`: after auth, fetch `/api/me` (or use login response) to populate `currentUser`; if `maintenance` is true and role != admin (should not happen; 503 caught) show maintenance screen; handle 503 `maintenance mode` in `request` as `MaintenanceError`; catch in polling/routing and render a maintenance screen with message for non-admin (and for admin show banner + toggle).
- Topbar: show `username (role)`; hide Password button when `authMode === "oidc"`; show a maintenance toggle button for admins (`Enable/Disable maintenance`) calling `api.maintenance`; show maintenance badge/indicator when `currentUser.maintenance`.
- Machine list/detail actions: hide/disable `Add machine` and `Check updates` for viewer; hide/disable detail action buttons (terminal, allow terminal, check update, regenerate token, delete), and hide password modal trigger for OIDC; keep GET views. Prefer hiding for viewers, but server still enforces.
- Terminal/live WS close: if `/api/ws` closes due to 401/expiry, polling fallback catches AuthError and shows login; terminal shows disconnected; on maintenance 503 show maintenance screen.

- [ ] **Step 3: Validate UI**

Run:
```bash
node --check web/static/app.js
```
Expected: exit 0.
Run the local visual check with an active server/agent in local mode (`make visual` or `tools/visual/check.mjs` with local server) and inspect `02-list.png`, `03-detail.png`: no layout regressions, viewer/operator controls hidden as configured.
For OIDC mode, verify manually against a local/fake OIDC provider or Keycloak: login page shows SSO button, callback sets session, `/api/me` returns role, viewer hides mutation controls, admin sees maintenance toggle and can toggle it; non-admin API gets 503 during maintenance.

- [ ] **Step 4: Commit**

```bash
git add cmd/server/main.go web/static/app.js web/static/styles.css web/static/index.html
git commit -m "feat(dashboard): add auth mode, role UI and maintenance toggle"
```

---

### Task 7: Documentation, ADR/dependency updates and full verification

**Files:**
- Modify: `docs/adr/0005-auth-users-and-machine-tokens.md` (or add ADR-0021; amend 0005 with auth modes/roles/OIDC/maintenance/security)
- Modify: `AGENTS.md` (server dependency allow-list add `coreos/go-oidc/v3`, `golang.org/x/oauth2`; auth/roles/maintenance architecture summary; auth config docs)
- Modify: `README.md` if quickstart flags changed (mention auth modes/Keycloak)
- Create/Modify: `deploy/README.md` (OIDC/Keycloak setup: realm/client, redirect URL, roles mapper into ID token, `ROOST_OIDC_*` env, Cloudflare `-trust-proxy`; maintenance mode note)
- Modify: `ROADMAP.md` (mark multi-user accounts/roles / OIDC auth shipped; note v2.0 auth plan)
- Modify: `SPECS.md` if auth/roles/activity sections need update

**Interfaces:**
- Consumes: all prior tasks.
- Produces: documented auth modes, roles, OIDC setup, maintenance mode, dependencies and operational notes.

- [ ] **Step 1: Update docs/ADR**

- Amend `docs/adr/0005-auth-users-and-machine-tokens.md`: explicit `local`/`oidc` modes, fixed roles and semantics, OIDC library/dependency budget decision, session claims, maintenance mode and WebSocket expiry/revocation, security hardening, fail-closed unmapped roles; keep local single-admin backward compatibility.
- Update `AGENTS.md`: server dependency allow-list includes `github.com/coreos/go-oidc/v3` and `golang.org/x/oauth2`; architecture bullets for auth modes/roles/maintenance/security headers; current status/ADR table if status changed.
- Add Keycloak/OIDC deployment instructions to `deploy/README.md` or `docs/` (client redirect URL, `ROOST_OIDC_*` configuration, client secret file/env, role mapper including realm/client roles in ID token, required Cloudflare `-trust-proxy`/HTTPS, maintenance toggle behavior). Do not include real secrets.
- Update `ROADMAP.md` backlog item for multi-user accounts/roles (mark OIDC roles done or v2.0 planned/completed as appropriate) and `SPECS.md` if needed.

- [ ] **Step 2: Full verification**

Run:
```bash
make check
GOOS=linux GOARCH=arm GOARM=7 go build ./cmd/server
```
Expected: gofmt/go fix no changes, tests pass, golangci-lint 0 issues, govulncheck no vulnerabilities; armv7 build succeeds.

- [ ] **Step 3: Commit**

```bash
git add docs/adr/0005-auth-users-and-machine-tokens.md AGENTS.md README.md deploy/README.md ROADMAP.md SPECS.md
git commit -m "docs: document OIDC auth, roles and maintenance mode"
```
