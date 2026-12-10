# ADR-0014: Server-driven agent self-update

- Status: Accepted
- Date: 2026-12-09
- Updated: 2026-12-10; manifest signing added by ADR-0016

## Context

Agents run on Linux, Windows and macOS. Reinstalling them by hand for every
release does not scale. The server already distributes agent binaries
(`/download/agent/...`) and is reachable from every agent.

## Decision

- The server serves `/download/agent/manifest.json` from `-agents-dir`. The
  manifest carries the release version, a SHA-256 for each `os/arch`, and an
  Ed25519 signature (ADR-0016).
- `make release` generates `manifest.json` alongside the agent binaries.
- The agent checks the manifest at startup and every 6 hours. `-no-update`
  disables checks.
- On a version mismatch, the agent downloads its platform asset, verifies the
  SHA-256, writes a temp file next to the executable, renames it over the binary,
  and `syscall.Exec`s the new binary with the same arguments and environment.
- Unix (Linux/macOS) only in v1. Windows self-update is deferred; Windows agents
  are updated with the installer.

## Consequences

- An update restarts the agent; active WebSocket and terminal sessions drop and
  reconnect.
- The binary directory must be writable by the agent user (systemd runs as root;
  the macOS installer uses `~/.local/bin`).
- The manifest is signed; a compromised server cannot forge an update without
  the operator's private key (ADR-0016). The binary SHA-256 is still verified.
- Any version difference triggers an update, including a downgrade. Rollback is
  a republish of an older signed manifest; update channels are deferred.
- Windows agents require manual updates.

## Alternatives considered

- **`guionardo/go/release`** — rejected: embedded swapper binaries are not
  committed, so the package cannot build as a dependency (ADR-0012).
- **GitHub Releases directly** — requires outbound internet on every agent and
  a published repository; the server is already the distribution point.
- **Signed manifest** — adopted in ADR-0016 after the initial checksum-only
  implementation.
