# ADR-0015: Non-root service users and terminal privilege boundary

- Status: Accepted
- Date: 2026-12-09
- Updated: 2026-12-10; Linux defaults to an existing non-root login user; 2026-12-20 Windows optional dedicated non-admin account

## Context

The agent ran as **root** under systemd, so its PTY inherited root: opening a
dashboard terminal gave a root shell. The agent only needs to read metrics and
process data and run a shell; the server only binds ports above 1024 (8080,
9091). A root terminal violates least privilege and expands the blast radius of
any PTY or agent compromise.

## Decision

- On Linux the **server** runs as the system user `roost`. The **agent** runs as
  an existing non-root login user selected at install: `--user`, defaulting to
  `$SUDO_USER`. If no existing user is available, the installer creates the
  hardened `roost-agent` system user as a fallback.
- An existing-user install keeps a normal unit (no `NoNewPrivileges`,
  `ProtectSystem`, or `PrivateTmp`), so the terminal inherits that user's home,
  environment, and `sudo` rights. The per-machine terminal allowlist is the gate.
- The fallback `roost-agent` install keeps the hardened unit; its terminal cannot
  sudo.
- The agent binary directory and config are owned by the service user so
  self-update can replace the binary. The server binary and agent distribution
  directory are root-owned and read-only to the agent.
- The agent reads `ROOST_SERVER` and `ROOST_TOKEN` from a `0600` config sourced
  into its environment; the token is no longer passed as a command-line
  argument.
- macOS runs the agent as the installing user (launchd).
- Windows runs the scheduled task as the installing user with `RunLevel Limited`
  instead of `SYSTEM` by default, warning when that account is in
  Administrators. `install-agent.ps1` also supports a dedicated non-admin
  identity: `-User NAME` reuses an existing account and `-CreateUser` creates
  (or reuses) a local account defaulting to `roost-agent` with a random
  unreported password. Explicit accounts in Administrators are rejected; the
  installer grants `SeBatchLogonRight` for S4U, resets ACLs on the managed
  agent/log directories and token file, and grants read/modify access only to
  the agent account (plus `SYSTEM`/Administrators where appropriate). The
  interactive `RoostAgentIdle` helper stays under the installing user because
  idle input is session-specific; the agent reads its state file from
  `logs\idle`.

## Consequences

- Terminal capability equals the service user. With an existing admin user,
  `sudo` works as it normally would; a compromised agent or PTY has that user's
  access. This is a deliberate tradeoff, gated by dashboard auth and the
  per-machine terminal allowlist.
- The fallback `roost-agent` system user remains least-privilege and cannot sudo.
- Process visibility matches the service user; an admin user sees more than a
  dedicated system user.
- Server and agent users are separated; upgrades must preserve service-user
  directory ownership.
- Self-update requires the agent's own directory to be writable by the service
  user.
- Windows S4U tasks run without storing a password; the installer grants the
  dedicated account `SeBatchLogonRight` (existing accounts in other nested
  admin groups should still be verified as non-admin by the operator). A
  dedicated account isolates the terminal, file-transfer roots, process list
  and SMART access from the installing user's profile; grant it access to the
  roots/drives you want it to manage, and expect SMART permission remediation
  when `smartctl` needs elevation. Re-running with another account resets
  managed directory ACLs, removing the previous service account's access.

## Alternatives considered

- **Built-in `LocalService` on Windows** — avoids creating a user, but its
  profile and per-folder permissions are less intuitive for terminal and
  file-transfer roots; the installer uses an explicit local account instead.
- **Keep the dedicated `roost-agent` user and grant sudoers** — the agent would
  still need `NoNewPrivileges` removed and a rule to become the login user; this
  is equivalent access with more moving parts.
- **`-terminal-user` with setuid/CAP_SETUID** — requires root-equivalent
  capabilities and more code.
- **Per-session user switching** — OS-specific and fragile.
