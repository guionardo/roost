# OIDC authentication and roles — design

- Date: 2026-12-15
- Status: Proposed (awaiting approval)
- Related: ADR-0005 (local users + machine tokens), ADR-0009 (TLS termination), ADR-0012 (dependency budget)

## Intent

Add multi-user access with three fixed roles for a future public deployment, while keeping the simple single-admin mode for small/self-hosted installs. Authentication mode is explicit in configuration: either **local** (one admin account, as today) or **OIDC** (Keycloak or any standard OpenID Connect provider; users and credentials live in the identity provider).

## Goals

- `local` mode stays exactly the current single-admin username/password login; no local user table or role UI.
- `oidc` mode signs users in through an OIDC Authorization Code flow and maps IdP claims/groups to `admin`, `operator`, or `viewer`.
- Users with no mapped role are denied access; there is no default role.
- Role enforcement is server-side on every protected HTTP API and WebSocket route, with dashboard controls hidden/disabled for viewers.
- **Maintenance mode**: an admin can turn on a global switch that blocks all non-admin users while admins keep access.
- Hardening suitable for internet exposure: TLS via Cloudflare Tunnel/HTTPS proxy, secure cookies, OIDC state/nonce/PKCE validation, Origin/CSRF protection, security headers, and login/auth-endpoint throttling.

## Non-goals

- Mixed local + OIDC login on the same server; switching requires a config change and restart.
- Managing OIDC users or their roles from Roost (Keycloak/IdP admin does that); no local multi-user accounts.
- TOTP/MFA inside Roost (the IdP owns it).
- Per-machine user ACLs; any operator/admin controls every machine, any viewer views every machine.
- A persistent Roost audit database; security events are logged with the server's existing `slog` output.
- RP-initiated IdP logout, token refresh loops, multiple simultaneous OIDC providers, and local password change in OIDC mode.

## Decisions from discussion

- Three fixed roles: **admin**, **operator**, **viewer**.
- `admin` and `operator` have the same permissions inside Roost today (view, terminal, add/remove machines, machine updates/tokens/allowlist). `admin` exists as the IdP-side superuser role; user management happens in the IdP.
- `viewer` is read-only.
- Auth mode is explicit configuration: `local` (single admin) or `oidc`; no mixed mode.
- An OIDC user without a recognized role is denied.
- Maintenance mode is global: while enabled, only `admin` can access the system; operators and viewers are blocked immediately, including closing their already-open terminal and live-refresh WebSockets.
- Long-lived WebSockets (terminal and `/api/ws`) are closed when their session expires; authorization is not checked only at upgrade time.
- OIDC is the v2.0 path for public internet access, with Keycloak already available on k3s; keep configuration generic for other OIDC providers.

## Design calls (assistant; override if wrong)

1. **Generic OIDC config** (flags with env fallbacks):
   - `-auth-mode local|oidc` (default `local`)
   - `-oidc-issuer` (HTTPS discovery URL), `-oidc-client-id`
   - client secret from environment (`ROOST_OIDC_CLIENT_SECRET`) or secret file, never required in argv
   - `-oidc-redirect-url` (registered callback URL, e.g. `https://roost.example.com/auth/callback`)
   - `-oidc-role-claim` (dot-separated claim path, default `realm_access.roles`; supports arrays/strings, e.g. `groups` or `resource_access.roost.roles`)
   - `-oidc-role-map` (comma-separated `claimValue=roostRole`, default identity `admin=admin,operator=operator,viewer=viewer`; unrecognized values ignored)
   - `-oidc-provider-name` (login button label, default `SSO`)
   - scopes default `openid profile email`; validate required flags at startup and refuse to start in `oidc` mode if missing/invalid. Reject non-HTTPS issuers except loopback for local development.
2. **OIDC dependency:** use `github.com/coreos/go-oidc/v3` and `golang.org/x/oauth2` rather than hand-rolling discovery/JWKS/signature verification; record the server dependency budget change in ADR-0005/AGENTS. Verify ID token signature, issuer, audience, expiry, and nonce; PKCE S256; state/nonce/PKCE verifier stored in short-lived (10 min) HttpOnly, SameSite=Lax cookies scoped to the auth path, Secure under HTTPS/trusted proxy. Read role claims from the verified ID token claims (document Keycloak's mapper requirement to include roles in the ID token).
3. **Role conflict rule:** if multiple mapped roles are present, choose the highest (`admin > operator > viewer`). No mapped role → 403 (after OIDC login, show an "access denied / no role assigned" page and clear or withhold the session cookie).
4. **Session model:** after successful local auth or OIDC callback, issue the same HS256 JWT cookie as today, adding claims for role (`role`), auth mode (`amr`/mode, e.g. `mode:"oidc"`), and subject (`sub`; username for local). `Auth.Require` rejects tokens whose auth mode does not match the configured mode, unknown roles, or missing user identity. Session TTL stays 12 h; role changes/removal at the IdP take effect on next sign-in or session expiry. Logout clears the session cookie.
5. **Maintenance mode:** persist a `maintenance` boolean in the existing control store (atomic JSON, no new storage). Expose admin-only `POST /api/maintenance` with `{"enabled": true|false}`; log the change via `slog` with the acting username. While enabled, the auth middleware rejects every non-admin request (HTTP API and WebSocket upgrades) with `503 Service Unavailable` and `{"error":"maintenance mode"}`; OIDC login for a non-admin is also denied with the maintenance message and no session cookie. Admins are unaffected and see a maintenance indicator/toggle in the dashboard. Local mode has only the admin account, so the switch has no effect there (the endpoint may remain available to that admin).
   **Live connection registry:** authenticated WebSocket connections (`/api/ws` and terminal sessions) register an entry with the session username, role, and expiry. Enabling maintenance immediately closes every non-admin connection (closing the browser terminal WebSocket triggers the existing cleanup that sends `term_close` to the agent and ends the PTY; close live-refresh sockets too). Unregister on normal close.
6. **WebSocket session expiry:** session JWT carries `exp`; when the WebSocket is opened, store its expiry and schedule/check closure at `exp`. At expiry the server closes `/api/ws` and terminal sockets (terminal path sends `term_close` to the agent/ends the PTY). Clients fall back to the existing polling/login flow (`/api/ws` reconnect or 401 on API calls; terminal shows disconnected). Tests cover an expired WebSocket being closed and the agent receiving `term_close`.
7. **Authorization matrix:**
   - **viewer**: read-only GET endpoints: `/api/me`, `/api/server`, `/api/machines`, `/api/machines/{id}`, `/api/machines/{id}/processes`, `/api/machines/{id}/logs`, and the read-only `/api/ws` live refresh stream.
   - **operator / admin**: everything a viewer can do, plus mutating machine endpoints: `POST /api/machines`, `DELETE /api/machines/{id}`, `PATCH /api/machines/{id}` (terminal allowlist), `POST /api/machines/{id}/token`, `POST /api/machines/{id}/update`, `POST /api/agents/update`, and the terminal WebSocket `GET /api/machines/{id}/terminal`.
   - **local admin**: all permissions as today, including `POST /api/password`; in OIDC mode `POST /api/password` and `POST /api/login` are disabled (`404`/`403`), and the local bootstrap admin flags are ignored/unused.
   - Public endpoints stay public: `/healthz`, `/download/...`, agent `/agent/ws` (machine-token auth), separate `/metrics` listener (bearer token).
8. **UI:** add a public endpoint returning auth mode/provider name (e.g. `GET /api/auth/config`) so the login page renders either the current local form or a "Sign in with <provider>" link to `/auth/login`; `/api/me` returns `username`, `role`, display name/email if available, and maintenance state. Hide/disable Add machine, Delete/Regenerate token/Check update/Allow terminal/Open terminal and password controls for viewers; show the maintenance toggle and indicator to admins; keep server-side checks authoritative. OIDC mode hides the password dialog and Change password.
9. **Public hardening details:**
   - Cookies: `HttpOnly`, `SameSite=Lax`, `Secure` when HTTPS/trusted proxy (existing helper); auth-flow cookies short-lived and cleared after callback.
   - Reject cross-site state-changing requests and WebSocket upgrades by validating `Origin` against the configured public host/request host when present; keep `SameSite=Lax` defense in depth.
   - Security headers on HTML/static/API responses: `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY` / CSP `frame-ancestors 'none'`, `Referrer-Policy: no-referrer`, a restrictive `Content-Security-Policy` compatible with the vendored xterm.js assets (no external scripts/styles beyond self; allow `style-src 'self' 'unsafe-inline'` only if required by existing inline style usage), and `Cache-Control: no-store` on auth/API JSON.
   - Keep login rate limiting (5 failures/min/IP, persisted); add the same throttle to OIDC start/callback endpoints and log callback failures without secrets/tokens.
   - Document that public deployment must use HTTPS (Cloudflare Tunnel) and `-trust-proxy` when behind the tunnel; validate at startup/log a warning if OIDC mode is used without an HTTPS redirect URL.
10. **Config/ADR updates:** extend ADR-0005 with auth modes, OIDC role mapping, session claims, maintenance mode, live-connection revocation, WebSocket expiry, and deny-by-default; record the new server dependencies in ADR-0005/AGENTS. Add deployment docs for Keycloak (realm/client, redirect URL, roles mapper to ID token, env secret) and Cloudflare/trust-proxy.

## Constraints

- No cgo; Linux ARMv7 server build stays clean; server RSS budget < 50 MB with ~20 machines.
- No disk writes on hot paths; user/role data is not stored locally in OIDC mode; control-store JSON remains local-mode users/JWT secret/machines.
- Keep the existing agent protocol/WSS and terminal relay unchanged; only browser auth/authorization and login UI change.
- Local mode must remain backward compatible for existing deployments (existing admin user/control.json works without migration).

## Testing and verification

- Role mapping unit tests: array/string/dotted claim paths, multiple roles precedence (`admin > operator > viewer`), unmapped claim denied, unknown mapping values ignored.
- Session/authorization tests: local admin accepted only in local mode; OIDC session rejected in local mode and vice versa (mode claim mismatch); missing/unknown role rejected; matrix tests for every route: viewer gets 200 on reads and 403 on mutations/terminal WS; operator/admin allowed on machine mutations/terminal; local admin password change works in local mode and is disabled in OIDC mode.
- OIDC flow tests with an `httptest` fake provider: discovery/JWKS, code exchange with PKCE, invalid state/nonce/audience/issuer/expired token rejected, unmapped role denied with no session cookie, successful login sets session and `/api/me` returns role/username.
- Maintenance mode tests: admin toggle persists in control.json and survives restart; non-admin GET/POST/terminal WS receives 503 while enabled; enabling maintenance closes already-open non-admin terminal/live WebSockets and the agent receives `term_close`; admin requests/connections still succeed; OIDC callback for non-admin during maintenance creates no session; toggle off restores access; non-admin cannot toggle (403).
- WebSocket expiry tests: opening a WebSocket with a short/expired session expiry closes it at expiry (no further frames; terminal sends `term_close`); unexpired session stays open.
- CSRF/Origin and security-header tests; rate-limit tests for auth endpoints; `make check` (fmt, go fix, vet, tests, golangci-lint, govulncheck); cross-builds including `linux/arm GOARM=7`.
- Manual/visual dashboard check in local mode (unchanged) and OIDC mode with a Keycloak client against a local/tunneled deployment, including viewer button hiding and SSO login.

## Open choices left to the builder

- Exact OIDC library versions available under Go 1.27.5 and their dependency footprint; confirm with `go get`/`go mod tidy` before finalizing the ADR dependency note.
- Shape of the public auth-config endpoint/JSON and login page markup within the existing plain-HTML/JS dashboard.
- Exact CSP string after checking inline styles/scripts in `web/static`.
