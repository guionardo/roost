# ADR-0015: Non-root service users and terminal privilege boundary

- Status: Accepted
- Date: 2026-12-09

## Context

The agent ran as **root** under systemd, so its PTY inherited root: opening a
dashboard terminal gave a root shell. The agent only needs to read metrics and
process data and run a shell; the server only binds ports above 1024 (8080,
9091). A root terminal violates least privilege and expands the blast radius of
any PTY or agent compromise.

## Decision

- On Linux the **server** runs as the system user `roost` and the **agent** as
  `roost-agent`.
- The agent binary lives in a directory owned by `roost-agent` so self-update can
  replace it. The server binary and the agent distribution directory are
  root-owned and read-only to the agent.
- The agent reads `ROOST_SERVER` and `ROOST_TOKEN` from a `0600` config sourced
  into its environment; the token is no longer passed as a command-line
  argument.
- Terminal sessions inherit `roost-agent`. `NoNewPrivileges=true` prevents
  setuid escalation, including `sudo`.
- macOS runs the agent as the installing user (launchd).
- Windows runs the scheduled task as the installing user with `RunLevel Limited`
  instead of `SYSTEM`; a dedicated non-admin account is recommended.

## Consequences

- The dashboard terminal is non-root. Root actions require a deliberate sudoers
  rule and removing `NoNewPrivileges`, or `su` with root credentials.
- Process visibility may be slightly reduced: some fields of root-owned
  processes can be unreadable to `roost-agent`.
- Server and agent users are separated; upgrades must preserve directory
  ownership.
- Self-update requires the agent's own directory to be writable by
  `roost-agent`.
- Windows S4U tasks run without storing a password; verify the account has the
  required logon rights on managed hosts.

## Alternatives considered

- **Keep root and drop privileges in the PTY** — complex and leaves the agent
  itself privileged.
- **`-terminal-user` with setuid** — requires root and more code.
- **Per-session user switching** — OS-specific and fragile.
