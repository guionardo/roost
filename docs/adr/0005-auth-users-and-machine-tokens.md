# ADR-0005: Authentication: local admin, OIDC roles and per-machine agent tokens

- Status: Accepted
- Date: 2026-12-09
- Updated: 2026-12-15 (auth modes, OIDC roles, maintenance mode, hardening)

## Context

Roost originally had a single local admin (bcrypt user + HS256 JWT cookie) and
per-machine agent tokens. Exposing the dashboard outside the LAN (v2.0) needs
multi-user sign-in through an identity provider, fixed role tiers, a way to
lock out non-admins during maintenance, and hardening suitable for the public
internet, while keeping the single-admin local mode unchanged for small
deployments.

## Decision

### Auth modes (explicit, no mixed login)

- `-auth-mode local|oidc` (env `ROOST_AUTH_MODE`, default `local`). Unknown
  values refuse startup. Local login and OIDC login are never both enabled.
- **Local mode** is backward compatible: one bcrypt admin user in the control
  store, `POST /api/login`, `POST /api/password`, and bootstrap
  `-admin-user`/`-admin-pass`. Local sessions carry `role=admin`.
- **OIDC mode** signs users in via OpenID Connect (Keycloak or any compliant
  provider). `POST /api/login` and `POST /api/password` return 404 with the
  local-auth-disabled error; bootstrap admin flags are ignored with a warning.
  Users and roles are not stored in Roost; the control store keeps only
  machines, token hashes, the JWT secret, login throttle state and maintenance.

### Roles and authorization

Three fixed roles: **admin** > **operator** > **viewer**.

- `admin` and `operator` have identical machine permissions: read APIs, add or
  delete machines, patch the terminal allowlist, regenerate tokens, trigger
  updates, and open terminals. `admin` additionally toggles maintenance mode
  and (in local mode) changes the password.
- `viewer` is read-only: `/api/me`, `/api/server`, machine list/detail,
  processes, logs and the live `/api/ws` stream. Mutations and terminal return
  403. The dashboard hides mutation controls for viewers; server-side
  middleware is authoritative.
- Every protected HTTP route and WebSocket checks role membership at the
  handler boundary. No per-machine user ACLs.
- **OIDC role mapping:** `-oidc-role-claim` (env `ROOST_OIDC_ROLE_CLAIM`,
  default `realm_access.roles`) is a dot-separated path to a string or array
  claim in the verified **ID token**. `-oidc-role-map` (env
  `ROOST_OIDC_ROLE_MAP`) is a comma-separated `claimValue=role` list; the
  default is the identity map for `admin`, `operator`, `viewer`. A custom map
  replaces the default entirely; values must be valid roles. Unrecognized claim
  values are ignored; if multiple mapped roles are present the highest rank
  wins. No mapped role is **deny by default**: the callback returns 403 with an
  access-denied page and sets no session cookie.

### OIDC flow and dependency budget

- Uses `github.com/coreos/go-oidc/v3` (v3.22.0) and `golang.org/x/oauth2`
  (v0.38.0) instead of hand-rolling discovery, JWKS and JWT verification. The
  transitive `github.com/go-jose/go-jose/v4` is indirect. These are approved
  additions to the server dependency budget (AGENTS.md).
- Authorization Code flow with PKCE S256; scopes `openid profile email`.
  Provider discovery fetches the issuer configuration at startup with a 15 s
  timeout. `-oidc-issuer`, `-oidc-client-id`, `-oidc-redirect-url` and the
  client secret are required; issuer and redirect URL must be absolute HTTPS
  (HTTP only for loopback in local development). `-oidc-provider-name` (env
  `ROOST_OIDC_PROVIDER_NAME`, default `SSO`) labels the dashboard button.
- The client secret is read from `ROOST_OIDC_CLIENT_SECRET` or
  `-oidc-client-secret-file` (file takes precedence; keep it out of argv and
  logs). No secret is ever logged.
- Login generates random state and nonce plus an OAuth2 PKCE verifier, stores
  them in `HttpOnly`, `SameSite=Lax`, `Secure` (HTTPS/trusted proxy) cookies
  scoped to `/auth` for 10 minutes, and redirects to the provider.
- Callback validates `state` against its cookie in constant time, exchanges the
  code with the PKCE verifier, verifies the ID token (signature, issuer,
  audience, expiry) and checks the token `nonce` in constant time. Temporary
  cookies are cleared on every callback path.
- Session identity comes from `preferred_username` → `email` → `sub`; display
  name comes from `name` → username.
- `/auth/login` and `/auth/callback` use the shared 5-attempts/minute per
  client-IP limiter with distinct keys, persisted across restarts; failures
  log reasons without tokens or secrets.

### Session claims and expiry

- Local and OIDC logins issue the same HS256 JWT cookie (12 h TTL):
  `sub` (username), `name`, `role`, `auth_mode`, `iat`, `exp`. The signing
  secret is 32 random bytes persisted in the control store.
- Sessions are rejected if the role is invalid, the subject is empty, or the
  `auth_mode` claim differs from the configured mode. OIDC role changes at the
  IdP take effect on the next sign-in (role is a session snapshot).
- Cookies are `HttpOnly`, `SameSite=Lax`, and `Secure` when direct TLS or
  behind a trusted proxy (`-trust-proxy` / `ROOST_TRUST_PROXY=1` plus
  `X-Forwarded-Proto: https`). Logout clears the cookie; RP-initiated IdP logout
  is out of scope.
- Browser WebSockets (`/api/ws` and terminal) register their session username,
  role and expiry in an in-memory registry. Each socket is closed when its
  session expires; closing an open terminal socket triggers the normal cleanup
  that sends `term_close` to the agent and ends the PTY.

### Maintenance mode

- Global boolean persisted in the control store (`maintenance` in
  `control.json`), toggled by admins through the dashboard or
  `POST /api/maintenance` with `{"enabled": true|false}`. Non-admins get 403.
- While enabled, any non-admin authenticated request gets 503
  `{"error":"maintenance mode"}` (existing non-admin sessions included), and
  non-admin OIDC sign-in is denied 503 with no session cookie. Enabling closes
  every already-open non-admin `/api/ws` and terminal socket through the
  connection registry (terminal sends `term_close` to the agent). Admins stay
  signed in and unaffected. `/healthz` and `/api/auth/config` remain public.
- In local mode the only account is admin, so the switch is present but has no
  practical effect.

### Public-internet hardening

- Origin guard: state-changing requests (non-GET/HEAD/OPTIONS) to `/api/` and
  `/auth/`, and WebSocket upgrades, reject a present `Origin` unless its host
  matches the request host or the configured OIDC redirect host (403). Absent
  `Origin` (CLI, agents) is allowed.
- Every response carries `X-Content-Type-Options: nosniff`, `X-Frame-Options:
  DENY`, `Referrer-Policy: no-referrer`, a restrictive `Content-Security-Policy`
  (`default-src 'self'`; self-hosted scripts/styles plus `'unsafe-inline'`
  styles; self/data images; self/ws/wss connections; `frame-ancestors 'none'`;
  `base-uri 'self'`). `/api/` and `/auth/` responses add `Cache-Control:
  no-store`.
- Login failures are limited to 5 per minute per client IP; attempts persist in
  the control store. Forwarded client headers (`CF-Connecting-IP`,
  `X-Real-IP`, `X-Forwarded-For`) are honored only with `-trust-proxy`.

### Agents

- Each machine gets a 32-byte random bearer token generated by the server at
  machine creation and shown **once**.
- Only a SHA-256 hash of the token is stored (tokens are high-entropy, so a
  fast hash is sufficient; bcrypt is unnecessary here).
- The agent sends `Authorization: Bearer <token>` on the WSS handshake; the
  server looks the machine up by token hash.
- Revocation = regenerate the machine's token.

## Consequences

- Local single-admin deployments need no migration or new flags; existing
  control files load unchanged.
- OIDC sessions remain stateless; no session table or local user directory.
  Role changes are picked up at next login (or when a 12 h session expires).
- Unmapped IdP users fail closed with no session cookie.
- The IdP must emit roles in the **ID token** (Keycloak's realm-role mapper
  does not include them by default; see `deploy/README.md`). The default claim
  path matches Keycloak's `realm_access.roles`.
- Custom `-oidc-role-map` values replace the default identity map rather than
  extending it.
- Maintenance state is stored in the same atomic JSON file, written on toggle
  only; WebSocket closure is in-memory and does not touch disk.
- Still no per-machine user ACLs: any operator/admin controls every machine,
  any viewer views every machine.
- Changing the local password rotates the JWT secret and signs out every
  session, including the one that made the change.
- Losing a machine token requires regenerating it and updating the agent.

## Alternatives considered

- **Server-side session store** — extra state for no gain; revocation is
  handled by the short-lived cookie, mode claim, maintenance closure and WS
  expiry.
- **Reverse-proxy header authentication (`Remote-User`/groups)** — trusts the
  proxy to authenticate; OIDC in the server validates tokens directly and
  works with the generic provider setup.
- **Hand-rolled OIDC/JWKS verification** — more security-sensitive code than
  the audited `go-oidc`/`x/oauth2` libraries.
- **Mixed local + OIDC login or local user table** — ambiguous identity and
  role source; keep local as the single-admin fallback and let the IdP own
  users for multi-user deployments.
- **Default role for unmapped users** — fails open; rejected in favor of
  deny-by-default.
- **Shared agent secret** — no per-machine revocation or audit.
- **Stdlib HMAC-signed cookie instead of JWT** — hand-rolling token signing is
  more error-prone than the audited library.
