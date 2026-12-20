# Terminal reconnect/resume — design

- Date: 2026-12-20
- Status: Proposed
- Related: ADR-0007 (PTY/ConPTY terminal relay), ADR-0005 (roles/auth/maintenance), ADR-0004 (no server-side history)

## Intent

Keep an interactive terminal shell alive across a browser/network interruption and let the same browser resume it with no lost output, while keeping the existing one-session-per-machine, allowlist, role, maintenance and session-expiry rules.

Today closing the browser WebSocket sends `term_close` and kills the PTY. A brief network drop or page refresh therefore loses the shell. This slice adds a bounded reconnect window and in-memory output replay in the server relay.

## Goals

- Browser WebSocket/network drop does not immediately kill the PTY; the session stays reserved for a bounded grace period (default **2 minutes**) with a bounded output buffer (**128 KiB**) in server memory.
- Same browser/tab automatically reconnects with a per-session resume token and receives only the missed output after its last received offset, then resumes live I/O and resize.
- Page refresh: if the machine is still `terminal_busy` and the tab still has the resume token in `sessionStorage`, the detail page offers **Resume terminal** and reopens the xterm with the replay tail.
- Explicit Close, agent disconnect, PTY exit, maintenance force-close, session expiry, or grace timeout terminate the session and release the machine slot.
- Explicit Close while the browser WS is down still asks the server to terminate immediately through an authenticated HTTP close endpoint when reachable; if the network is entirely down the session expires at the grace deadline.
- Maintenance and JWT expiry also terminate grace-detached sessions (owner role/expiry are stored with the terminal, not only with the live WS connection).
- Stale resume tokens are detectable: the dashboard compares a non-secret `terminal_session_id` from the machine view with the stored session ID, so a new session does not show a broken **Resume terminal** action.
- No new Go dependencies, no disk writes, no session recording; memory per session bounded to 128 KiB.

## Non-goals

- Surviving server restart or agent reconnect (in-memory only; agent disconnect kills PTYs).
- Multiple terminal sessions per machine or resuming in a different tab/browser (token lives in that tab's `sessionStorage`).
- Session recording/scrollback history beyond the bounded replay buffer.
- Changing shell/PTY/ConPTY behavior, credentials, allowlist, or roles.

## Design decisions

### Protocol (`internal/protocol`)

- Add `TypeTermReady = "term_ready"` and:
  ```go
  type TermReady struct {
      SessionID   string `json:"session_id"`
      ResumeToken string `json:"resume_token"`
      GraceSeconds int   `json:"grace_seconds"`
  }
  ```
- Add `Offset int64 \`json:"offset,omitempty"\`` to `TermData`. The agent still sends offset 0; the server assigns each output chunk's starting byte offset when buffering/delivering, and the browser uses `offset + len(decodedBytes)` as its next offset.
- Add `TerminalSessionID string \`json:"terminal_session_id,omitempty"\`` to `MachineView` (non-secret id of the current terminal session, used by the dashboard to discard stale resume tokens; resuming still requires the secret token).
- Existing `term_open`/`term_data`/`term_resize`/`term_close` messages are unchanged otherwise. Resuming never sends `term_open` again.

### Server hub (`internal/server/hub.go`)

- Constants/vars: `terminalReplayLimit = 128 << 10`, `terminalReplayChunk = 32 << 10`, `terminalResumeGrace = 2 * time.Minute` (test-overridable).
- `terminal` keeps `id`, `machineID`, `token` (32 random bytes hex via crypto/rand), owner metadata (`role Role`, `expires time.Time` from the creating session), output chunks `[]termChunk{offset int64, data []byte}`, `totalOffset`, `attached *terminalAttachment`, and `timer *time.Timer`.
- Expiry/security: `handleMaintenance` calls `Hub.TerminateNonAdminTerminals()` in addition to `CloseNonAdmin()`, so detached non-admin sessions die when maintenance turns on. Detach arms the grace timer for `min(terminalResumeGrace, timeUntil(owner.expires))`; owner session expiry terminates even a detached session. Resume verifies maintenance/expiry for the new authenticated session and never revives a terminated session.
- `terminalAttachment` has its own `data chan protocol.TermData` (256), `exit chan protocol.TermExit` (1), and `done chan struct{}`; closing `done` detaches/retires an older attachment when a new resume for the same token takes over.
- `StartTerminal` reserves the one slot, generates the resume token, records owner role/expiry, and returns the terminal; second start still returns `ErrTerminalBusy`.
- `TerminalSessionID(machineID)` returns the current session ID for `MachineView` (empty when free). `TerminalForcedTerminate(session)` / maintenance calls terminate non-admin sessions even when detached.
- `AttachTerminal(sessionID, offset)` replaces any existing attachment (closes old `done`), cancels the grace timer, attaches a new subscriber, and returns replay frames covering `[max(offset, oldestBufferedOffset), totalOffset)` in ≤32 KiB `TermData` chunks with their original offsets. If `offset` is ahead of `totalOffset`, clamp to `totalOffset`.
- `LookupTerminal(machineID, token)` returns the session ID only when the machine is busy and `subtle.ConstantTimeCompare` matches; used by the resume handler before upgrade.
- `deliverTermData` assigns the start offset, appends a chunk, trims chunks/buffer to the 128 KiB window, and sends to the current attachment non-blocking (drop-on-full shortcut unchanged).
- `deliverTermExit` removes the session immediately (freeing `terminal_busy`), stops any timer, and delivers the exit to an attached handler; detached exits simply clean up.
- `DetachTerminal(sessionID, att)` only detaches if `att` is still current, then arms a `time.AfterFunc(terminalResumeGrace, ...)` expiry; expiry removes the session and sends `term_close` to the agent.
- `TerminateTerminal(sessionID)` removes the session, stops the timer, closes the current attachment, sends `term_close` to the agent, and notifies live dashboards. `EndTerminal` remains as a no-agent-message cleanup for pre-upgrade failure/tests.
- `Unregister` (agent disconnect) removes that machine's terminal, stops timers, delivers a `term_exit{code:-1,error:"agent disconnected"}` to an attached browser, and notifies; no `term_close` is sent to the dead agent.

### Server terminal WebSocket (`internal/server/server.go`)

- Same authenticated route `GET /api/machines/{id}/terminal` with existing machine/allowlist/online/role checks.
- Initial connection (no `token`): start terminal session, upgrade, send `term_ready` (session ID, resume token, grace seconds), attach at offset 0, send `term_open` to the agent, then relay as today.
- Resume connection (`?token=<resume_token>&offset=<bytes>`): validate token+machine with `LookupTerminal` before upgrade (409 on missing/stale token); upgrade; attach at requested offset, send `term_ready`, write replay frames **before** live frames, do not resend `term_open`.
- Browser messages: `term_data`/`term_resize` forwarded as before; `term_close` triggers `TerminateTerminal`.
- Unexpected browser WS close/read/write error: detach (keep PTY and schedule grace) unless `terminalForcedClose(sess)` is true (`sess.ExpiresAt` elapsed or maintenance active for non-admin); forced close terminates immediately. Existing maintenance/session-expiry tests must still observe `term_close` to the agent.
- Agent exit/disconnect paths write `term_exit` as before; handler return does not double-terminate/replay.
- On attach takeover, old handler exits via attachment `done` without terminating the session.
- Add `POST /api/machines/{id}/terminal/close` (role `operate`, authenticated session) taking `{"token":"..."}`: if the machine exists and the token matches its current terminal, call `TerminateTerminal` (sending `term_close` to the agent); return 204 idempotently for missing/stale token so the client can clear local state. This lets **Close** while reconnecting terminate promptly without waiting for the grace timer.

### Dashboard (`web/static/app.js`)

- Terminal state stores `token`, `sessionId`, `offset`, `graceSeconds`, `ended`, `reconnecting`, retry timer and current WebSocket. On `term_ready`, store `{token, session_id, grace_seconds}` in `sessionStorage` under `roost.terminal.<machineId>` and update the state token/session.
- On `term_data`, write decoded bytes and advance offset from `env.data.offset` when present (fallback cumulative length for compatibility).
- On unexpected WS close while modal is active and not `ended`/explicit close and after `term_ready`: show a reconnect notice and attempt to reconnect with `?token=...&offset=<offset>` using exponential backoff (0.5 s → max 5 s) until the grace deadline; on reconnect/replay show reconnected. Stop and clear stored token on `term_exit`, explicit Close, or if machine detail reports `terminal_busy=false`.
- Explicit Close (`closeTerminal`, route change, toggle disable) cancels reconnect timer, clears stored session and closes WS/terminal; if the WS is open send `term_close`, otherwise POST `/api/machines/{id}/terminal/close` with the stored token (best effort; if unreachable the session expires at grace).
- Detail page action: when `terminal_busy` and stored `session_id === m.terminal_session_id`, button becomes **Resume terminal** and opens the terminal modal with the token (new xterm; server replays the buffered tail); busy with a different/absent session ID clears stale storage and remains disabled **Terminal busy**. When `terminal_busy` is false, clear stored token. Initial open never sends a token.
- On failed reconnect/close, refresh machine detail: if `terminal_busy` is false or `terminal_session_id` no longer matches stored session, stop retrying, clear stored token and show session ended; otherwise keep retrying with backoff until grace deadline. Bounded retries; do not reconnect after `term_exit`, agent disconnect, explicit close or expiry.

## Testing and verification

- Hub tests: start/busy/token; attach/deliver assigns offsets; detach keeps busy; resume with offset replays exact missed bytes and no duplicates; offset older than buffer replays from oldest; trimming caps at 128 KiB; new attach closes old attachment; grace expiry frees machine and sends `term_close`; explicit terminate sends `term_close`; exit frees slot/delivers to attached; unregister delivers agent-disconnected exit and frees slot.
- Server WS tests with fake agent: initial handshake sends `term_ready` token + `term_open`; browser drop keeps session busy and no `term_close`; agent output during detach; resume `?token&offset` receives replay + live; resume with wrong/missing token 409; resumed input reaches agent; explicit `term_close` terminates; maintenance/session expiry still force `term_close`; existing tests updated for new handshake; `POST /terminal/close` terminates with matching token and is idempotent/no-op otherwise.
- Hub/security tests: detach expiry shorter than grace when owner JWT expires; `TerminateNonAdminTerminals` kills detached non-admin sessions (not admin); `TerminalSessionID` set/cleared with session lifecycle; stale session ID cannot be resumed.
- Browser: `node --check web/static/app.js`; local headless Chrome smoke (real agent/PTY) opening terminal, force-closing the browser WS via Chrome DevTools/network offline or server test hook, verifying reconnect/resume without losing shell; detail page shows **Resume terminal** only for matching `terminal_session_id`, clears stale token otherwise, and Close while reconnecting triggers the HTTP close endpoint (or expiry if unreachable).
- Docs: update ADR-0007 (updated date, bounded graceful resume, token/buffer/grace defaults, non-goals), AGENTS terminal bullet, ROADMAP mark `[-] Terminal reconnect/resume` as `[x]`, and SPECS if needed. `make check`, cross-builds, and `git diff --check`.
