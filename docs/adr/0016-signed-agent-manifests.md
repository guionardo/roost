# ADR-0016: Signed agent manifests

- Status: Accepted
- Date: 2026-12-10
- Updated: 2026-12-10; replay protection added by ADR-0019

## Context

Agents self-update from `/download/agent/manifest.json` (ADR-0014). The manifest
carries a SHA-256 per binary, but both manifest and checksums are served over the
same channel. A compromised server — or anyone who can answer for it on the LAN —
can publish a different binary with a matching checksum. Operators need a way to
prove that an update came from a release they produced.

## Decision

- Release manifests are signed with **Ed25519**.
- The **private key stays with the operator**, outside the repository
  (`~/.roost/agent-signing.key`, mode `0600` by default). The **public key is
  compiled into the agent** (`internal/agent.UpdatePublicKey`).
- `cmd/agent-manifest -gen-key <path>` generates a key pair and prints the public
  key. `make release SIGNING_KEY=<path>` signs the manifest; CI requires the
  `AGENT_SIGNING_KEY` repository secret and refuses to publish an unsigned release.
- The signed payload is the canonical JSON of the manifest with the `signature`
  field empty. The agent verifies the signature before reading the version or
  downloading anything, then still verifies the binary SHA-256.
- Unsigned or invalid manifests are rejected. An agent with no public key
  configured refuses all updates rather than silently accepting unsigned ones.
- **Rollback** is an operator action: republish a previous signed manifest and its
  binaries. Agents update on any version difference, including a downgrade.
- **Update channels** (stable/beta) are not part of v1.

## Consequences

- A compromised server cannot forge an update without the private key.
- Losing the private key requires generating a new pair, rebuilding agents with
  the new public key, and reinstalling agents once by hand; signed updates cannot
  bootstrap a key change.
- CI fails closed without `AGENT_SIGNING_KEY`. Forks must generate their own key
  pair and replace the public key in the agent source.
- The signature does not hide the manifest; version and asset names remain public.
- An attacker who obtains the private key can sign any update, including a
  downgrade. Protect the key accordingly.
- Rollback via republish also means an older signed manifest is accepted; there is
  no monotonic version counter to reject replays.

## Alternatives considered

- **HMAC with a shared secret** — rejected: the secret would ship in every agent
  binary and could be extracted to forge updates.
- **TLS certificate pinning** — protects the channel, not a compromised origin,
  and complicates LAN HTTP and certificate rotation.
- **Checksums only** — current state; does not authenticate the publisher.
