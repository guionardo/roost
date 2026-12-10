# ADR-0009: TLS termination strategy

- Status: Accepted
- Date: 2026-12-09

## Context

Credentials, terminal sessions and agent traffic all cross the network. The
server is initially LAN-only. When external machines are added over WAN, the
server will be exposed through a **Cloudflare Tunnel**, which terminates TLS with
a public certificate and forwards to the server over plain HTTP. There is no need
for in-binary certificate management or validation.

## Decision

- Speak **plain HTTP on the LAN**. No in-binary TLS, ACME, or certificate
  validation in v1.
- WAN exposure goes through **Cloudflare Tunnel**: Cloudflare terminates TLS and
  forwards to the server; browsers and agents use `https://` / `wss://` with
  Cloudflare's public certificate.
- Mark the session cookie `Secure` when the request arrives over HTTPS
  (`X-Forwarded-Proto: https`, as set by Cloudflare) and `-trust-proxy` is set.
- With `-trust-proxy`, forwarded client headers (`CF-Connecting-IP`,
  `X-Real-IP`, `X-Forwarded-For`) also key the login rate limit. Keep the flag
  off for direct LAN access so clients cannot spoof those headers.
- Optional direct `-tls-cert` / `-tls-key` is **deferred**, not part of v1.

## Consequences

- No certificate lifecycle on the NanoPi board.
- LAN traffic is unencrypted; acceptable on a trusted network and documented.
- Trust is delegated to Cloudflare for WAN access.
- Forwarded headers are ignored unless `-trust-proxy` is set. With it, they set
  the cookie `Secure` flag and the login rate-limit key; they never grant
  authorization.
- The tunnel must forward WebSocket upgrades (agent WSS and terminal sessions).

## Alternatives considered

- **Embedded ACME (Let's Encrypt)** — more code and failure modes; out of scope.
- **Direct TLS cert/key flags** — deferred, not needed with the tunnel.
- **Self-signed helper** — not applicable.
