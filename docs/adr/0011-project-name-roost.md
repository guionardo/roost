# ADR-0011: Project name — Roost

- Status: Accepted
- Date: 2026-12-09

## Context

The project needs a name used for the Go module path, the two binaries, the data
directory and documentation. It is a monitoring + remote-access fleet where
lightweight agents report to one server.

## Decision

Name the project **Roost**.

- Module: `github.com/guionardo/roost`
- Binaries: `roost` (server) and `roost-agent` (agent).

The metaphor is a place agents return to (heartbeat) that you watch and reach from
remotely; the server is the roost, the monitored machines are the birds.

## Consequences

- Directory names `cmd/server` / `cmd/agent` stay as-is; only the built binary
  names (`-o roost`, `-o roost-agent`) reflect the brand.
- The working directory `mesh-lab` is not renamed here; renaming the checkout is
  a filesystem operation outside the scope of this decision.

## Alternatives considered

- **Aerie** — eagle's high nest; good vantage metaphor, ambiguous pronunciation.
- **Perch** — short and literal, but collides with a well-known research model.
- **Muster** — "roll call of machines" fits status tracking, weaker for remote
  access.
- **Vane / Lodestar / Beacon / Vigil / Lattice** — rejected: well-established
  projects already use these names.
