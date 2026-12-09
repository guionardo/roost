# ADR-0006: Embedded Vue dashboard via go:embed

- Status: Superseded by ADR-0013 (plain HTML/JS chosen for v1)
- Date: 2026-12-09

## Context

The spec requires a single server binary with the web UI embedded and **no
Node.js in production**. The dashboard needs a terminal and live metrics.

## Decision

- Dashboard is a Vue 3 + Vite app under `web/`.
- `npm run build` emits `web/dist`; the server embeds it with `go:embed` and
  serves it (gzip, fingerprinted assets).
- Node/Vite are build-time tools only; the production artifact is the Go binary.

## Consequences

- Server binary grows by the compressed UI (~100–150 KB) — negligible for RAM.
- UI changes require a rebuild; CI runs the frontend build before `go build` so
  `dist` never goes stale.
- No runtime Node dependency on the NanoPi.
- Embedded files are read-only; no server-side templating.

## Alternatives considered

- **Plain HTML/JS, no build step** — the leanest build, but rejected by the
  operator in favor of Vue.
- **Server-side templates** — poor fit for a live, websocket-driven UI.
