# ADR-0003: JSON control store instead of SQLite

- Status: Accepted
- Date: 2026-12-09
- Updated: 2026-12-10; flush budget measured

## Context

The server must run on a NanoPi NEO Air: Allwinner H3 (Cortex-A7, **32-bit
ARMv7 only**), **512 MB RAM**, 8 GB eMMC. Persistent control data is tiny:
local users and registered machines. Metrics are *not* persisted here
(ADR-0004).

SQLite is undesirable: `modernc.org/sqlite` (pure Go) is memory-hungry on ARM,
`mattn/go-sqlite3` needs cgo which is painful to cross-compile for armv7.

## Decision

Persist control data in a single atomic JSON file `data/control.json` (mode
0600), held in memory and guarded by one mutex.

- Write = temp file + `fsync` + `rename`.
- `last_seen` is kept **in memory** while running and is **not** written per
  heartbeat. The file is flushed on registration/token changes, on a debounced
  timer (5 min), and on shutdown.
- Metrics are never persisted.

## Consequences

- One mutex, whole file in memory (a few KB) — no DB driver in the server.
- Crash or power loss loses up to 5 min of `last_seen`; acceptable, it is an
  approximation. Registration and token changes are flushed immediately.
- Avoids continuous eMMC writes that would wear cheap flash.
- No SQL queries; access patterns are "load all" and "find by id/token", which
  is all the control plane needs.
- Backup = copy one file.

## Flush budget (measured 2026-12-10)

- `control.json` is ~2.5 KB with 5 machines and ~5.6 KB with 20 machines.
- A 5-minute flush is 288 writes/day, ~1.6 MB/day at 20 machines.
- Even assuming 10x flash write amplification (~16 MB/day, ~5.8 GB/year), this is
  far below the ~24 TB endurance of an 8 GB eMMC at 3,000 P/E cycles. The board's
  service life, not the flash, is the limit.
- Login-attempt persistence and control changes add rare writes, not hot-path
  traffic. The 5-minute interval stays.

## Alternatives considered

- **SQLite (`modernc`)** — heavier RSS; still pure Go but slower on ARM.
- **SQLite (`mattn`, cgo)** — leaner but complicates armv7 cross-builds.
- **bbolt** — an extra dependency for data this small.
- **JSONL append log** — more code to compact/rotate for no benefit here.
