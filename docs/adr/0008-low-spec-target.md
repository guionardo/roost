# ADR-0008: Low-spec target contract (NanoPi NEO Air)

- Status: Accepted
- Date: 2026-12-09

## Context

Primary deployment target is a NanoPi NEO Air: Allwinner H3, quad Cortex-A7
@1.2 GHz, **32-bit ARMv7**, **512 MB DDR3**, 8 GB eMMC. The board is also used
to validate the low-spec requirement.

## Decision

The server must honor a low-spec contract:

- Build `GOOS=linux GOARCH=arm GOARM=7` (H3 is 32-bit; `arm64` is not an option).
  No cgo.
- `-ldflags="-s -w"` for a smaller binary.
- Set `runtime/debug.SetMemoryLimit(64 << 20)` and run with `GOGC=50` to bound
  the heap well below the default.
- **RSS budget: < 50 MB** with up to ~20 machines connected.
- **No disk writes on hot paths**: `last_seen` stays in memory (ADR-0003);
  metrics never touch disk (ADR-0004).
- Bounded buffers everywhere (per-connection send queues, metric ring, terminal
  relay channel); drop-oldest rather than grow unbounded.
- Measure actual RSS on the board before releasing a build.

## Consequences

- Server stays within a fraction of the 512 MB.
- Armv7 build only for this board; cgo dependencies are disallowed in server code.
- Generic throttling/backpressure code may be needed to enforce budgets.
- Performance is modest; terminal and relay must avoid per-byte allocations
  where practical.

## Alternatives considered

- **arm64** — unsupported by the H3.
- **cgo SQLite** — rejected (ADR-0003).
