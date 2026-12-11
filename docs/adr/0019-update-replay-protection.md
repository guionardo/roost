# ADR-0019: Update replay and rollback protection

- Status: Accepted
- Date: 2026-12-10

## Context

ADR-0016 signs agent manifests, so a compromised server cannot forge a release.
The signature alone does not prevent replaying an older **validly signed**
manifest, which would downgrade an agent. Rolling back intentionally is a
legitimate operator action, so the mechanism must distinguish "operator chose an
older version" from "an attacker replayed an old manifest".

## Decision

- Manifests carry a monotonically increasing `sequence` (int64). The generator
  defaults it to `UnixNano`; `make release SEQUENCE=...` allows an explicit value
  for an intentional rollback.
- Two signatures are present:
  - `signature` over the legacy payload `{version, assets}`, preserving updates
    for agents that predate sequence support;
  - `sequence_signature` over `{version, sequence}`, required by agents that
    implement replay protection.
- Agents `v0.0.19+` require a positive sequence and a valid sequence signature.
  They persist the highest applied sequence in `agent-update.seq` next to the
  executable (0600, atomic temp+rename).
- A manifest with a lower sequence than the stored high-water mark is rejected.
  A manifest with the same sequence is accepted only to retry the same pending
  version; if the version is already current it reports `up_to_date`.
- The higher sequence is written **before** downloading/replacing the binary. A
  failed update may therefore be retried with the same sequence; it cannot be
  replayed once a higher sequence has been applied.
- Rollback is a new signed manifest with an older version and a **higher**
  sequence. Republishing an old signed manifest is rejected as a replay.
- Stable/beta channels are separate follow-up work; a single sequence applies to
  the single manifest stream for now.

## Consequences

- An attacker who can serve files but lacks the private key cannot downgrade an
  agent with an old manifest.
- The agent binary directory must be writable for `agent-update.seq`; this is
  already required for self-update.
- Losing or corrupting the sequence file makes the agent fail closed: it reports
  a failed check instead of silently accepting a manifest. An operator can remove
  the file to reset the high-water mark deliberately.
- Agents before `v0.0.19` verify the legacy signature and ignore the sequence, so
  they can still update to the first sequence-aware release.
- The legacy signature remains necessary until all supported agents verify
  sequence signatures; it can be removed in a later major release.
- Each update channel has an independent sequence high-water file, so switching
  channels does not compare their sequence values.

## Alternatives considered

- **Add sequence to the existing signed payload** — breaks signature verification
  in agents that only know `{version, assets}` and cannot update to the new build.
- **Leave sequence unsigned** — an attacker could inflate it and deny future
  legitimate updates.
- **TLS pinning** — protects transport, not a compromised origin or a replayed
  signed file.
- **Hash-chain of manifests** — stronger history, but more state and tooling than
  needed for a single-operator deployment.
