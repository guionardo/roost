# ADR-0014: Server-driven agent self-update

- Status: Accepted
- Date: 2026-12-09
- Updated: 2026-12-10; signing (ADR-0016), Windows wrapper,
  `check_update`/`update_status`, replay protection (ADR-0019)

## Context

Agents run on Linux, Windows and macOS. Reinstalling them by hand for every
release does not scale. The server already distributes agent binaries
(`/download/agent/...`) and is reachable from every agent.

## Decision

- The server serves `/download/agent/manifest.json` from `-agents-dir`. The
  manifest carries the release version, a SHA-256 for each `os/arch`, an
  Ed25519 signature (ADR-0016), and a signed monotonic sequence (ADR-0019).
- `make release` generates `manifest.json` alongside the agent binaries.
- The agent checks the manifest at startup and every 6 hours. `-no-update`
  disables checks. The server can also send `check_update` over the agent
  WebSocket to trigger an immediate check; the dashboard exposes per-machine
  **Check update** and bulk **Check updates** actions.
- A `check_update` request with an envelope ID is answered with `update_status`:
  `up_to_date`, `updating`, or `failed`, with current/target versions and an
  error. The API returns the agent's status; older agents that do not answer
  fall back to comparing the stored machine version with the manifest.
- On a version mismatch, the agent downloads its platform asset, verifies the
  signature and SHA-256, and writes a temp file next to the executable.
- **Unix:** rename the temp file over the binary and `syscall.Exec` the new
  binary with the same arguments and environment.
- **Windows:** rename the running `roost-agent.exe` to `.old`, move the new
  binary into place, and exit with status 1. The installer-generated
  `agent-run.cmd` loops on exit code 1 and starts the new binary itself; the
  scheduled task restart policy is a backup. A `.old` file is removed on the
  next start.
- **Channels:** the agent selects `-update-channel stable|beta`. Stable fetches
  `manifest.json` and `/download/agent/...`; beta fetches
  `beta/manifest.json` and `/download/agent/beta/...`. Each channel has its own
  sequence high-water mark and assets live under `agents/beta`.

## Consequences

- An update restarts the agent; active WebSocket and terminal sessions drop and
  reconnect.
- The binary directory must be writable by the agent user: systemd uses a
  root-owned wrapper, macOS uses `~/.local/bin`, and the Windows installer
  grants the installing user modify rights on `C:\ProgramData\Roost\agent`.
- The Windows task sets `ExecutionTimeLimit` to zero; without it Task Scheduler
  would stop the long-running agent after its default three-day limit.
- The Windows wrapper loop keeps the agent under the task process and restarts
  it after an update; the Task Scheduler restart policy is only a fallback.
- The installer stops the wrapper/agent and re-registers the scheduled task
  before replacing the binary. This clears stale task state such as
  `0x800710E0` (Task Scheduler refused the request).
- Windows agents older than the first self-updating build cannot bootstrap this
  path; run the updated installer once. After that, updates are automatic.
- Agents older than `v0.0.17` do not send `update_status`; the API falls back to
  version comparison until they are updated.
- The manifest is signed; a compromised server cannot forge an update without
  the operator's private key (ADR-0016). The binary SHA-256 is still verified.
- Any version difference triggers an update, including a downgrade. Rollback
  now requires a new signed manifest with a higher sequence; replaying an older
  manifest is rejected (ADR-0019).
- A beta agent never sees stable releases and vice versa; promoting a beta build
  to stable is a separate signed release into the stable directory.

## Alternatives considered

- **`guionardo/go/release`** — rejected: embedded swapper binaries are not
  committed, so the package cannot build as a dependency (ADR-0012).
- **GitHub Releases directly** — requires outbound internet on every agent and
  a published repository; the server is already the distribution point.
- **Signed manifest** — adopted in ADR-0016 after the initial checksum-only
  implementation.
