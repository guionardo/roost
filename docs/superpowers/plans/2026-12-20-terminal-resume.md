# Terminal reconnect/resume Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Keep a terminal session and its server-side output replay alive across browser WebSocket/network drops and page refills for a bounded grace window, with secure per-session resume.

**Architecture:** The hub terminal session becomes independent of a single browser WebSocket attachment: it holds a random resume token, owner role/expiry, a bounded chunked output buffer and offsets, one current attachment, and a grace timer. The server WebSocket handler attaches/detaches instead of ending the session, sends `term_ready` and replays missed `term_data` by offset; a small token-authenticated HTTP close endpoint releases immediately. The dashboard auto-reconnects with its in-memory offset and offers **Resume terminal** after refresh using `sessionStorage` + `terminal_session_id`.

**Tech Stack:** Go 1.27 (stdlib `crypto/rand`, `crypto/subtle`, `time.AfterFunc`, existing gorilla/websocket), existing protocol/hub/server, plain embedded JS/xterm.js.

**Spec:** `docs/superpowers/specs/2026-12-20-terminal-resume-design.md`

## Global Constraints

- No new Go dependencies, no cgo, no disk writes, no session recording.
- Defaults: **2 min** grace (`terminalResumeGrace`), **128 KiB** replay limit (`terminalReplayLimit`), **32 KiB** replay chunks (`terminalReplayChunk`), 32 random bytes hex resume token.
- One terminal session per machine; existing `terminal_allowed`, operator/admin roles, maintenance and JWT-expiry rules remain enforced.
- Detached maintenance/JWT-expiry must terminate, not outlive the grace: terminal records owner role/expiry; maintenance calls terminate non-admin terminals; detach timer is capped by owner expiry.
- Explicit Close sends `term_close` when WS is open, otherwise best-effort POST `/api/machines/{id}/terminal/close` with token; otherwise session expires at grace.
- Existing `term_open`/`term_data`/`term_resize`/`term_close` behavior and agent protocol stay compatible; resume never sends `term_open`.
- Dashboard uses CSP-safe DOM/JS via existing `h()`, no inline scripts; resume token lives only in authenticated WS `term_ready` and `sessionStorage` (`roost.terminal.<machineId>`), never in logs.

## Review Focus

- Browser WS read/write failure vs explicit Close vs maintenance/JWT expiry: unexpected failure detaches and keeps PTY/timer; explicit Close/maintenance/expiry/agent unregister/PTY exit reliably frees slot and sends `term_close` when appropriate; no double-send or orphan PTY.
- Replay/offset edge cases: initial offset 0; resume at exact last offset; offset inside buffer; offset older than trimmed buffer (starts at oldest available, no duplicate/gap beyond trimmed); offset ahead of total (replay nothing); replay chunks always before live frames; buffer stays ≤128 KiB; existing attached channel close does not close shared channels.
- Resume authorization/security: wrong/missing/stale token rejected; token tied to machine and constant-time compared; takeover of same token closes old attachment but does not kill PTY; maintenance/JWT expiry prevents reviving detached sessions; token not logged.
- Stale dashboard token: machine busy with another/no session ID must not show broken **Resume terminal**; mismatch/busy=false clears `sessionStorage`; explicit Close/term_exit/expiry stops retries; page refresh with matching session ID replays buffered tail.
- Race/lifecycle: hub lock ordering avoids deadlocks (never call `Send`/notify while holding `h.mu` when they re-lock); timers stopped/replaced on attach/terminate; handler returning after attachment takeover does not detach new attachment; agent exit/disconnect frees `terminal_busy` and delivers exit to attached browser.

---

### Task 1: Protocol fields and hub terminal sessions

**Files:**
- Modify: `internal/protocol/protocol.go`
- Modify: `internal/server/hub.go`
- Modify: `internal/server/hub_test.go`

**Interfaces:**
- Consumes: existing `Hub`, `terminal`, `agentConn`, `protocol`.
- Produces:
  - `const TypeTermReady = "term_ready"`
  - `type TermReady struct { SessionID string \`json:"session_id"\`; ResumeToken string \`json:"resume_token"\`; GraceSeconds int \`json:"grace_seconds"\` }`
  - `TermData.Offset int64 \`json:"offset,omitempty"\``
  - `MachineView.TerminalSessionID string \`json:"terminal_session_id,omitempty"\``
  - Hub constants/vars: `terminalReplayLimit = 128 << 10`, `terminalReplayChunk = 32 << 10`, `terminalResumeGrace = 2 * time.Minute`.
  - `type terminalOwner struct { role Role; expires time.Time }`
  - `func (h *Hub) StartTerminal(machineID, sessionID string, owner terminalOwner) (*terminal, error)` (terminal has `token`, `owner`, `chunks`, `totalOffset`, `attached`, `timer`).
  - `type terminalAttachment struct { data chan protocol.TermData; exit chan protocol.TermExit; done chan struct{}; once sync.Once }` with `close()`.
  - `func (h *Hub) TerminalSessionID(machineID string) string`
  - `func (h *Hub) LookupTerminal(machineID, token string) (string, error)` (constant-time compare, `ErrTerminalNotFound`).
  - `func (h *Hub) AttachTerminal(sessionID string, offset int64) (*terminalAttachment, []protocol.TermData, error)` (replaces old attachment, cancels timer, returns replay).
  - `func (h *Hub) DetachTerminal(sessionID string, att *terminalAttachment)` (only if still current; arms min(grace, owner expiry) timer).
  - `func (h *Hub) TerminateTerminal(sessionID string)` (remove maps, stop timer, close attachment, send `term_close` to agent, notify).
  - `func (h *Hub) TerminateNonAdminTerminals()` (terminate all sessions whose owner role is not `RoleAdmin`, sending `term_close` for each).
  - Keep `EndTerminal(sessionID string)` as no-agent-message cleanup for pre-upgrade failures/tests; keep `deliverTermData`/`deliverTermExit` signatures; add `ErrTerminalNotFound = errors.New("terminal session not found")`.

**Hub behavior:**
- `StartTerminal` reserves `machineTerm` + `terminals`, rejects busy with `ErrTerminalBusy`, generates token via 32 random bytes hex (`newResumeToken`).
- Output buffer is chunked (`type termChunk struct{ offset int64; data []byte }`): append copies the chunk at `totalOffset`, increments total, trims oldest chunks/partial chunk so total retained bytes ≤ `terminalReplayLimit` (oldest offset advances).
- `deliverTermData`: under lock find session, assign start `Offset` before append, buffer chunk, copy current attachment; after unlock send non-blocking to attachment `data` (drop full, honoring existing shortcut).
- Replay: oldest offset = first chunk offset or `totalOffset`; `start = max(offset, oldest)`, clamp `> totalOffset` to `totalOffset`; emit ≤ `terminalReplayChunk` `TermData` slices with exact `Offset` and cloned bytes; no replay when `start >= totalOffset`.
- `AttachTerminal`: if old attachment exists call `old.close()`; stop timer; create new attachment; return replay snapshot under lock (live data goes into new channel after attach, preserving replay-before-live order).
- `DetachTerminal`: if current att matches, set `attached=nil`, stop old timer if any, timer duration = `terminalResumeGrace` capped by `time.Until(owner.expires)` when nonzero; `<=0` schedules immediate expiry. Expiry removes session if still unattached, sends `term_close`, notifies.
- `TerminateTerminal`: remove maps, stop timer, take attachment, close attachment `done`, send `term_close` to machine agent outside lock, notify. No-op if missing.
- `deliverTermExit`: under lock remove maps/stop timer; if attached send exit (buffered 1) and leave handler to write `term_exit`; if detached just remove/notify. Slot is freed immediately even while handler writes.
- `Unregister` agent disconnect: when machine has terminal session, remove maps/stop timer, deliver `TermExit{SessionID:sid, Code:-1, Error:"agent disconnected"}` to attached attachment if any, notify (no `term_close` to dead agent). Detached session cleaned.
- `TerminateNonAdminTerminals`: collect matching sessions/agent IDs under lock (remove, stop timers, close attachments), unlock, send `term_close` per machine, notify once.

- [ ] **Step 1: Write failing hub tests**

Rewrite/extend `internal/server/hub_test.go`:
- `TestHubTerminalSession`: `StartTerminal("m1","s1",terminalOwner{role:RoleOperator})` returns non-empty `term.token`; `TerminalSessionID("m1")=="s1"`; second start errors `ErrTerminalBusy`; `TerminateTerminal("s1")` frees slot and `TerminalSessionID("m1")==""`.
- `TestHubTerminalAttachReplayAndTrim`: attach at 0; deliver `TermData{SessionID:"s1",Data:[]byte("hello")}` → attachment receives `Offset==0`, data `hello`; detach; deliver `world`; reattach with `offset=5` → replay exactly one frame `Offset==5` data `world`; reattach with offset `0` → replay `helloworld` split frames with offsets 0/5; reattach with huge offset → no replay. Test trimming by delivering >128 KiB (e.g. 5 × 32 KiB chunks), reattach offset 0 → first replay `Offset == total-limit`, sum bytes == limit, last frame ends at total.
- `TestHubTerminalTakeoverAndExit`: attach `a1`; attach again returns `a2` and `<-a1.done` closed; deliver data arrives on `a2` not `a1`; `deliverTermExit` frees busy and `a2.exit` receives exit code; detached exit frees slot without attachment.
- `TestHubTerminalGraceExpiry`: override `terminalResumeGrace = 40*time.Millisecond` (restore in cleanup); seed fake agent `ac := &agentConn{send: make(chan []byte,4), done: make(chan struct{})}` in `h.agents["m1"]` under lock; start/attach/detach; wait up to 1s until `!TerminalBusy("m1")`; read from `ac.send`, decode frame type `term_close` id `s1`.
- `TestHubTerminalOwnerExpiry`: owner `expires: time.Now().Add(40ms)`; detach with `terminalResumeGrace` long; wait up to 1s for expiry and term_close; ensures detach timer uses owner expiry.
- `TestHubTerminateNonAdminTerminals`: sessions owned by operator (m1) and admin (m2); call terminate; operator session freed + agent gets `term_close`, admin session remains busy.
- `TestHubTerminalCloseTakeover` verify old attachment done case in test.

- [ ] **Step 2: Run hub tests to verify they fail**

Run: `go test ./internal/server -run 'TestHubTerminal' -v`
Expected: compile failures for `terminalOwner`, `ErrTerminalNotFound`, new signatures/fields.

- [ ] **Step 3: Add protocol fields and implement hub changes**

Implement protocol fields exactly, then refactor `internal/server/hub.go` per behavior above. Use `crypto/subtle.ConstantTimeCompare` for token compare, `crypto/rand` + `encoding/hex` for token (already imported). Keep `EndTerminal` and update `machineTerm` cleanup loops to stop timers/close attachments safely. Never call `h.Send`/`h.notify` while holding `h.mu` if those functions re-lock (check `Send` implementation; if it uses RLock, gather targets and call after unlock).

- [ ] **Step 4: Run hub tests to verify they pass**

Run: `go test ./internal/server -run 'TestHubTerminal' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

Run `gofmt -w internal/protocol internal/server && make check`, then:
```bash
git add internal/protocol/protocol.go internal/server/hub.go internal/server/hub_test.go
git commit -m "feat(server): add resumable terminal hub sessions with replay buffer"
```

---

### Task 2: Server terminal handler, close endpoint and security lifecycle

**Files:**
- Modify: `internal/server/server.go`
- Modify: `internal/server/maintenance_test.go`
- Modify: `internal/server/authorization_test.go`
- Create: `internal/server/terminal_test.go`

**Interfaces:**
- Consumes: Task 1 hub API/protocol.
- Produces:
  - `handleTerminal` supports `?token=<resume_token>&offset=<bytes>` query; sends `TermReady` before replay; initial attach sends `term_open`; resume attaches without `term_open`.
  - `handleTerminalClose` on route `POST /api/machines/{id}/terminal/close` (operate role), body `{"token":"..."}`; 400 invalid JSON, 404 unknown machine, otherwise 204; if token matches active session for machine calls `TerminateTerminal` (sends `term_close`), else no-op 204.
  - `machineView` sets `TerminalSessionID: s.Hub.TerminalSessionID(m.ID)`.
  - `terminalShouldTerminate(sess Session) bool` (helper: `!sess.ExpiresAt.IsZero() && !time.Now().Before(sess.ExpiresAt)` OR `sess.Role != RoleAdmin && s.Store.Maintenance()`).
  - `handleMaintenance` calls `s.Hub.TerminateNonAdminTerminals()` when enabling maintenance.
  - `queryInt64` helper (or equivalent) for offset query parse with non-negative fallback 0.

**Handler flow:**
- Check machine exists/allowed/online as today. Read `sess, _ := sessionFrom(r.Context())` before starting.
- If `token != ""`: call `LookupTerminal(id, token)`; on error `409 {"error":"terminal session not found"}` before upgrade. Upgrade; `AttachTerminal(sessionID, offset)`; on error write `term_exit{code:-1,error:"terminal session ended"}` then close; do not send `term_open`.
- If no token: `StartTerminal(id, sessionID, terminalOwner{role: sess.Role, expires: sess.ExpiresAt})` (busy 409); upgrade (on failure `EndTerminal`); `AttachTerminal(sessionID, 0)`; on attach error cleanup; send `term_open` after attach (if Send fails Terminate/return).
- Both: set write deadline, write `term_ready` (`SessionID`, `resume_token=term.token` or validated query token, `GraceSeconds=int(terminalResumeGrace/time.Second)`), then write replay `term_data` frames; if any initial write fails: for initial/no `term_open` yet use `EndTerminal`; for resume `DetachTerminal`; for established initial after `term_open` detach unless forced. Keep `trackConn`/maintenance check; if forced check fails, `TerminateTerminal` and return.
- Read goroutine decodes browser `term_data`/`term_resize`, forwarding with session ID; on `term_close` signals `terminate=true`; on read error signals `terminalShouldTerminate(sess)`.
- Main select:
  - disconnect signal: true → `TerminateTerminal(sessionID)`; false → `DetachTerminal(sessionID, att)`; return.
  - `<-att.done`: return (takeover/terminated externally), do not detach again.
  - `td := <-att.data`: write `term_data` with assigned offset; on write error terminate if forced else detach; return.
  - `te := <-att.exit`: write `term_exit`; return (hub already freed slot on exit).
- Remove immediate `defer EndTerminal`/manual `term_close` on every disconnect; cleanup paths explicit per above.

- [ ] **Step 1: Write failing server/WS tests**

Create `internal/server/terminal_test.go` with helpers:
```go
func readTermReady(t *testing.T, ws *websocket.Conn) protocol.TermReady
func readTermData(t *testing.T, ws *websocket.Conn) protocol.TermData
func terminalWSStatus(t *testing.T, ts *httptest.Server, path string, cookie *http.Cookie, header http.Header) int
```
Tests:
- `TestTerminalInitialHandshakeAndDetailSession`: newWSTestEnv + httptest server + fake agent; dial `/api/machines/{id}/terminal` as operator; browser reads `term_ready` → non-empty session ID + 64-char hex token + GraceSeconds 120; agent reads `term_open` with session ID; `GET /api/machines/{id}` detail JSON has `terminal_busy=true` and `terminal_session_id == ready.SessionID`; agent sends `term_data{hello}` → browser receives `term_data` offset 0 data `hello`.
- `TestTerminalDisconnectResumeReplayAndClose`: continue initial handshake; browser computes offset 5; close browser WS; send agent `term_data{world}`; wait until session still busy (`srv.Hub.TerminalBusy(id)` true after 50ms; no terminate); dial resume path `/api/machines/{id}/terminal?token=<token>&offset=5`; read `term_ready` (same session ID/token); read replay `term_data` offset 5 `world`; agent sends `!` → browser gets offset 10 `!`; browser sends `term_data` `cmd\n` → agent receives same session ID/data; browser sends `term_close` → agent receives `term_close` same ID; poll until `terminal_busy=false`/`TerminalSessionID` empty.
- `TestTerminalResumeRejectsBadTokenAndBusy`: start session; dial no-token second WS → HTTP 409; dial `?token=bad` → 409; wrong machine token → 409; detail terminal_session_id matches active; after Terminate another machine? cover stale token after close → 409.
- `TestTerminalResumeTakeoverClosesOldAttachment`: start session/browser1 attached; dial browser2 with same `?token=&offset=0` while browser1 still open; browser2 gets `term_ready` + replay; browser1 WS closes (`expectWSClosed`); agent gets no extra `term_open`/`term_close`; agent output reaches browser2; closing browser2 with `term_close` frees slot.
- `TestTerminalCloseEndpoint`: start session; `POST .../terminal/close` with `{"token":"wrong"}` → 204 and still busy; with correct token → 204 and agent receives `term_close`; repeated close with same token 204 and no extra frame; unknown machine 404; invalid JSON 400.
- `TestTerminalDetachedMaintenanceTerminates`: start session as operator, close browser; POST `/api/maintenance` admin `{"enabled":true}`; agent receives `term_close`; `terminal_busy` false; disable maintenance afterwards.
- `TestTerminalDetachedOwnerExpiryTerminates`: issue operator cookie with short `srv.Auth.ttl` (~150ms) by temporarily setting ttl before `sessionCookie`; start terminal, close browser (detach); agent receives `term_close` within 2s even though grace is 2m; terminal_busy false.
- Existing `TestWebSocketTerminalMaintenance` and `TestWebSocketSessionExpiry` in maintenance_test.go must still pass: browser WS closes and agent receives `term_close` (now via `TerminateTerminal` after forced close detection). Keep reading agent `term_open` as before; update only if cleanup changes ordering.
- In `authorization_test.go` add route row `{name:"terminal close", method:http.MethodPost, path:"/api/machines/{id}/terminal/close", body:`{"token":"x"}`}` (viewer denied, operator/admin allowed; handler returns 204 for unknown token on existing machine).

- [ ] **Step 2: Run new server tests to verify they fail**

Run: `go test ./internal/server -run 'TestTerminal' -v`
Expected: failures/compile errors for missing handler/protocol/hub integration; existing route matrix fails for unregistered close route.

- [ ] **Step 3: Implement handler, route, close endpoint, maintenance hook, detail field**

Edit `server.go` per flow/interface. Register route `s.mux.Handle("POST /api/machines/{id}/terminal/close", operate(http.HandlerFunc(s.handleTerminalClose)))`. Add JSON decode limit 4096. Ensure `handleTerminalClose` uses `LookupTerminal` (token match) then `TerminateTerminal`; 204 always on valid JSON/machine. Add `TerminalSessionID` to `machineView`. Add `s.Hub.TerminateNonAdminTerminals()` in maintenance enable path (after `CloseNonAdmin`).

- [ ] **Step 4: Run terminal/server tests to verify they pass**

Run: `go test ./internal/server -run 'TestTerminal|TestWebSocketTerminal|TestWebSocketSessionExpiry|TestRouteAuthorizationMatrix|TestHubTerminal' -v && go test ./internal/server`
Expected: PASS (all existing server tests green).

- [ ] **Step 5: Commit**

Run `gofmt -w internal/server && make check`, then:
```bash
git add internal/server/server.go internal/server/maintenance_test.go internal/server/authorization_test.go internal/server/terminal_test.go
git commit -m "feat(server): resume terminal sessions across browser reconnects"
```

---

### Task 3: Dashboard auto-reconnect, resume button and close endpoint

**Files:**
- Modify: `web/static/app.js`

**Interfaces:**
- Consumes: `term_ready`, `term_data.offset`, `terminal_session_id` from Tasks 1–2, `api.closeTerminalSession`.
- Produces:
  - `api.closeTerminalSession(machineId, token)` → `request("/api/machines/"+encodeURIComponent(machineId)+"/terminal/close", {method:"POST", body:JSON.stringify({token})})`
  - `sessionStorage` helpers key `roost.terminal.<machineId>` storing `{token, session_id, grace_seconds}` safely (try/catch).
  - `openTerminal(machineId, resumeToken = null)` reconnect/resume logic described below.

**Browser behavior:**
- State: `{machineId, term, fit, ws, modal, onResize, token, sessionId, offset:0, graceSeconds:120, ready:false, closed:false, ended:false, reconnecting:false, reconnectTimer:null, reconnectDeadline:null, attempts:0}`.
- URL building: base `/api/machines/{id}/terminal?cols=<cols>&rows=<rows>`; when resuming append `&token=<encoded>&offset=<offset>`.
- `ws.onopen`: focus + `sendResize()` using current ws (make `term.onData`/`sendResize` read `state.ws` instead of captured const).
- `ws.onmessage`:
  - `term_ready`: `state.ready=true`, store token/sessionId/graceSeconds in state and `sessionStorage`; reset backoff/deadline; if reconnecting and announce flag write `\r\n[reconnected]\r\n` (only for auto-reconnect, not initial refresh resume).
  - `term_data`: decode, `term.write(bytes)`; offset = `typeof env.data.offset === "number" ? env.data.offset + bytes.length : state.offset + bytes.length`.
  - `term_exit`: `state.ended=true`, clear stored session, write existing error/code message, no reconnect.
- Unexpected close (not `closed`, not `ended`, ws is current):
  - If no token (initial failed): existing `[terminal unavailable: it may already be open on another session]` message, no retry.
  - Else if had token: set disconnect deadline once = now + graceSeconds*1000, write `[connection lost; reconnecting...]` once, schedule reconnect with backoff `min(500 * 2^attempts, 5000)` ms. On timer: fetch `api.machine(machineId)`; if `!terminal_busy` or (`terminal_session_id` set and !== stored `session_id`) → `finishDisconnected` (write ended, clear stored, mark ended, stop); if fetch fails (network offline) continue retry; otherwise call `connect(token, offset, announce=true)`. Stop when deadline passed; bounded memory/timers.
  - If reconnect opens and closes before `term_ready`: treat as failed attempt and schedule next backoff (same deadline); after deadline `finishDisconnected`.
- `closeTerminal()`: detach active pointer, mark `closed=true`, clear reconnect timer, clear stored session; if ws OPEN send `term_close`; else if token call `api.closeTerminalSession(machineId, token).catch(()=>{})`; close ws, dispose term, remove modal. Route changes/toggle disable keep calling this.
- Detail page:
  - Track `let terminalSessionId = "";` updated each poll from `m.terminal_session_id`.
  - On poll, `terminalBusy = !!m.terminal_busy`; if `!terminalBusy && !activeTerminal` clear stored session for `id`; `updateTerminalActions()`.
  - `updateTerminalActions`: read stored `{token, session_id}`; `canResume = terminalAllowed && terminalBusy && token && session_id && session_id === terminalSessionId`; disable button when `!terminalAllowed || (terminalBusy && !canResume)`; label `Terminal disabled` / `Resume terminal` / `Terminal busy` / `Open terminal`; title accordingly.
  - Click: if busy and `canResume` → `openTerminal(id, stored.token)`; if busy without canResume alert; else `openTerminal(id)` (new session, closeTerminal clears previous). After page refresh terminalBusy true + matching stored token shows Resume, opens new xterm and server replays buffered tail from offset 0.

- [ ] **Step 1: Implement JS helpers and terminal state machine**

Edit `web/static/app.js` API object, storage helpers, `closeTerminal`, `openTerminal`, detail button logic. Keep all DOM/HTML CSP-safe; no inline handlers/strings via innerHTML.

- [ ] **Step 2: Verify syntax and static behavior**

Run:
```bash
node --check web/static/app.js
go test ./web ./internal/server
```
Expected: node check exit 0; Go tests pass.

- [ ] **Step 3: Local headless Chrome smoke**

Using existing `tools/visual` puppeteer-core + local Chrome against a local server/agent built from this tree (with a machine token and `terminal_allowed=true`):
1. Install `page.evaluateOnNewDocument` wrapper: `class Capturing extends WebSocket { constructor(...a){ super(...a); window.__lastWS = this; } } window.WebSocket = Capturing;` so the current terminal WS can be closed from the test.
2. Log in, open detail, click Open terminal, wait for PTY prompt; type `echo before` and observe output.
3. Close the WS from the page (`window.__lastWS.close()`) without sending `term_close`; assert the terminal modal shows reconnecting/reconnected and `terminal_busy` stayed true during the drop; type `echo after` and verify the same shell responds (no new shell).
4. Reload the page while a terminal session is active; detail shows **Resume terminal** (matching `terminal_session_id`), click it, verify prior output from the replay buffer appears and input works.
5. Close the terminal; verify the machine returns to **Open terminal** on next poll, `sessionStorage` entry cleared, and no Resume button remains for a stale session. Report commands/output; temporary scripts stay outside git.

- [ ] **Step 4: Commit**

```bash
git add web/static/app.js
git commit -m "feat(dashboard): reconnect and resume terminal sessions"
```

---

### Task 4: Documentation and roadmap

**Files:**
- Modify: `docs/adr/0007-terminal-relay.md`
- Modify: `AGENTS.md`
- Modify: `ROADMAP.md`

**Content requirements:**
- `docs/adr/0007-terminal-relay.md`: update status/date (`Updated: 2026-12-20; bounded graceful reconnect/resume`); replace “Live only: no recording, no reconnect/resume” decision with bounded session resume: 2 min grace, 128 KiB in-memory replay, offset-based replay, 32-byte random resume token in `sessionStorage`/`term_ready`, one attachment (takeover), `POST /terminal/close` explicit close, owner role/JWT expiry and maintenance terminate detached sessions, agent disconnect/PTY exit still end session; no recording/server restart survival. Update consequences/alternatives accordingly (remove stale “session resume deferred”).
- `AGENTS.md`: update terminal architecture bullet (bounded reconnect/resume, replay buffer, token, close endpoint, maintenance/expiry behavior) and current status P2 line noting terminal reconnect/resume shipped; keep no-new-deps/no-recording statements.
- `ROADMAP.md`: mark `[-] Terminal reconnect/resume after a browser or network drop` as `[x]` with summary (bounded grace, replay, resume token, explicit close, maintenance/expiry termination, ADR-0007).

- [ ] **Step 1: Update ADR, AGENTS, ROADMAP**

Edit the three documents accurately against implementation. Keep Markdown links valid.

- [ ] **Step 2: Verify docs and final checks**

Run:
```bash
git diff --check
make check
node --check web/static/app.js
GOOS=linux GOARCH=arm GOARM=7 go build -o /dev/null ./cmd/server
GOOS=linux GOARCH=arm GOARM=7 go build -o /dev/null ./cmd/agent
GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/agent
GOOS=darwin GOARCH=arm64 go build -o /dev/null ./cmd/agent
```
Expected: all pass; `grep -n "Terminal reconnect" ROADMAP.md` shows `[x]`; `grep -n "reconnect" docs/adr/0007-terminal-relay.md AGENTS.md` reflects shipped behavior.

- [ ] **Step 3: Commit**

```bash
git add docs/adr/0007-terminal-relay.md AGENTS.md ROADMAP.md
git commit -m "docs: document terminal reconnect/resume and update roadmap"
```

---

## Final verification

- `make check` and `node --check web/static/app.js` green on final tree.
- Cross-builds (server armv7; agent linux armv7/windows/darwin) pass.
- `go test ./internal/server -run 'TestTerminal|TestHubTerminal' -v` green.
- Headless Chrome smoke verifies reconnect/resume without losing the shell, page-refresh **Resume terminal**, stale-token cleanup, and explicit Close releases session.
- Review new lock/timer paths for deadlocks/leaks; ensure no token logged/serialized in `MachineView`.
