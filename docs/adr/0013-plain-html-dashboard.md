# ADR-0013: Embedded plain HTML/JS dashboard (supersedes ADR-0006)

- Status: Accepted
- Date: 2026-12-09
- Updated: 2026-12-10; live refresh WebSocket; 2026-12-20 asset cache busting

## Context

ADR-0006 chose Vue 3 + Vite. Reconsidering it for a low-spec server and a
single-binary release: Vue does **not** affect server RSS (the browser runs it),
but it adds a Node/Vite step to the release path, a committed build output, and
~35 KB gzip over vanilla. The v1 dashboard is small — login, machine list,
machine detail (metrics + processes), terminal — and a real terminal needs
`xterm.js` regardless.

## Decision

- Dashboard is **plain HTML + vanilla ES modules + CSS** under `web/static/`,
  embedded with `go:embed`. No build step.
- `xterm.js` and its CSS are **vendored** under `web/static/vendor/`; a Makefile
  target refreshes the copy. It is the only non-trivial JS dependency.
- One ES module per view; a tiny render/state convention instead of a framework.
- Live updates use an authenticated `/api/ws` WebSocket. The server sends a
  `refresh` signal when live machine state changes; the view refetches through
  the JSON API. A 15-second poll is the fallback if the socket is unavailable.
- If the UI grows beyond ~6 views or needs complex shared state, adopt Alpine.js
  (no build step) or migrate to Vue. The server only serves a static directory, so
  the change stays at the asset layer.
- The root `index.html` is served by the server with local asset URLs versioned
  as `?v=<server version>` (`styles.css`, vendored xterm, `app.js`), and
  `app.js` propagates that query to the `sha256.js` import. `index.html` is
  `Cache-Control: no-cache` (tiny, revalidated) while versioned assets stay
  cacheable, so a server upgrade changes asset URLs and cannot be hidden behind
  a browser/CDN cache such as Cloudflare's static-file cache.

## Consequences

- `go build` alone produces the complete binary — no Node in the release path.
- Smaller binary and fewer build-time/supply-chain dependencies.
- Manual DOM updates; fine for 3–4 views, but watch for growth.
- `xterm.js` remains the bulk of the JS payload.

## Alternatives considered

- **Vue 3 + Vite** (ADR-0006) — superseded: build-step cost outweighs the benefit
  for this UI size.
- **Alpine.js** (~15 KB, no build) — a middle ground, deferred until needed.
- **Server-side templates** — poor fit for a live, websocket-driven UI.
