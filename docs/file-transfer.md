# File transfer

Roost can browse configured directories, inspect files, download files and
upload files on a machine from the dashboard over the existing authenticated
agent WebSocket. Roost never stages files on the server; the agent writes
uploads to a temp file in the destination directory and only commits after
server and agent SHA-256 verification.

## Enable and configure

1. **Configure roots on the agent** (required; there are no default roots):
   repeat `-transfer-root`, or set `ROOST_TRANSFER_ROOTS` using the OS path
   list separator (`:` on Linux/macOS, `;` on Windows). Roots are cleaned to
   absolute paths; duplicate roots are removed. Optional max size:
   `-transfer-max-bytes` or `ROOST_TRANSFER_MAX_BYTES` (default `104857600`,
   100 MiB; must be > 0, invalid value exits 2).
   ```bash
   roost-agent ... -transfer-root /srv/data -transfer-root /var/backups \
     -transfer-max-bytes 104857600
   # or
   ROOST_TRANSFER_ROOTS=/srv/data:/var/backups roost-agent ...
   ```
   If no roots are configured, file operations return `outside_roots`; the
   feature stays inert even if a machine is allowed.
2. **Editable roots (no direct machine access needed):** effective roots are
   the fixed bootstrap roots from `-transfer-root`/`ROOST_TRANSFER_ROOTS` plus
   editable roots persisted in a JSON file on the agent (default
   `transfer-roots.json` next to the agent log/status, e.g.
   `~/.local/state/roost-agent/transfer-roots.json` on Linux,
   `~/Library/Logs/Roost/transfer-roots.json` on macOS,
   `C:\ProgramData\Roost\logs\transfer-roots.json` on Windows; override with
   `-transfer-roots-file` / `ROOST_TRANSFER_ROOTS_FILE`). The running agent
   picks up file changes live on the next operation (no restart needed).
   - **Dashboard/API:** on the machine page click **Configure transfer roots**
     (available while file transfer is disabled, as long as the machine is
     online), edit one absolute directory per line, and save. Or use
     `GET /api/machines/{id}/files/roots` and `PUT` with
     `{"roots":["/srv/data", ...]}`. The files modal also exposes the same
     roots editor. Both require `operator`/`admin` and do not require
     `file_transfer_allowed` to be on.
   - **Agent CLI** (can be run via Roost terminal, automation, or any remote
     execution channel):
     ```bash
     roost-agent transfer-roots list
     roost-agent transfer-roots add /srv/data
     roost-agent transfer-roots remove /srv/data
     roost-agent transfer-roots clear
     # explicit file/log path if HOME/state differs from the service:
     roost-agent transfer-roots -roots-file /path/transfer-roots.json -log-file /path/agent.log list
     ```
     `add` requires an existing absolute directory; writes are atomic mode
     0600 and deduplicated; bootstrap flags/env roots remain read-only and are
     shown separately in the UI/API result (`persisted`, `static`, `effective`).
   - The **new machine token dialog** includes an instruction reminding you to
     configure transfer roots and click **Allow file transfer** after the agent
     connects.
   - **Security:** remotely adding a root grants file access inside that
     directory using the agent account; only operators/admins can change roots,
     and changes are logged as metadata (`file transfer roots changed`).
3. **Allow per machine:** on the machine detail page click **Allow file
   transfer** (or `PATCH /api/machines/{id}` with
   `{"file_transfer_allowed":true}`). The flag is persisted in `control.json`
   and defaults **off** for new and existing machines. Only
   `operator`/`admin` can toggle or use files; `viewer` is read-only (403).
   Disabling cancels active transfers for that machine.
4. Ensure the machine is online.

## Dashboard workflow

On the machine detail page, when file transfer is disabled and the machine is
online, **Configure transfer roots** opens the Files modal with the roots
editor (editable roots one absolute directory per line; bootstrap flags/env
roots are listed read-only). After roots are saved, click **Allow file
transfer**; the action becomes **Browse files**.

**Browse files** opens the Files modal:

- Roots view lists configured roots; click one to enter it. Directory view
  shows Name, Size, Modified and Download actions; directories open on click,
  file names show stat details in the status line, Up/Refresh navigate.
- **Upload**: choose a file, optionally check **Overwrite** (off by default),
  click Upload. Progress and Cancel are shown; errors such as `exists` or
  `too_large` appear in the status line. Uploads only work inside a directory
  (not the roots view).
- **Download**: click Download on a file. Progress is shown and Cancel aborts
  it. The dashboard streams the response through a pure-JS incremental SHA-256
  verifier (works over plain LAN HTTP too) and only saves the file if the hash
  matches `X-Roost-SHA256`; otherwise it reports a checksum error and saves
  nothing.

## HTTP API

All endpoints require an authenticated `operator`/`admin` session, allowed
machine and online agent. Paths are absolute paths on the target host, inside
configured roots.

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/api/machines/{id}/files?path=<abs dir>` (omit path for roots) | List directory or roots |
| `GET` | `/api/machines/{id}/files/stat?path=<abs path>` | Stat file/dir |
| `GET` | `/api/machines/{id}/files/download?path=<abs file>` | Stream file with `Content-Length`, `Content-Disposition`, `X-Roost-SHA256` |
| `PUT` | `/api/machines/{id}/files/upload?dir=<abs dir>&name=<name>&overwrite=false` | Stream raw body into file |
| `GET` | `/api/machines/{id}/files/roots` | Read `persisted`/`static`/`effective` roots and `max_bytes` |
| `PUT` | `/api/machines/{id}/files/roots` | Replace editable persisted roots: `{"roots":[...]}` |

Upload `overwrite` accepts `true`/`1` or `false`/`0` (default false). The roots
endpoints only need an online machine and an operator/admin session; the
browse/upload/download endpoints also need **Allow file transfer** enabled.
Root changes should use absolute existing directories on the target host.
Example:

```bash
curl -fsS -b cookies.txt \
  'http://server:8080/api/machines/<id>/files/upload?dir=/srv/data&name=report.bin&overwrite=false' \
  -X PUT --data-binary @report.bin
# {"path":"/srv/data/report.bin","size":1234,"sha256":"..."}

curl -fsS -b cookies.txt \
  'http://server:8080/api/machines/<id>/files/download?path=/srv/data/report.bin' \
  -o report.bin
sha256sum report.bin
```

Errors return JSON `{"error":"...","code":"..."}` with status mapping:
`outside_roots`/`invalid` 400, `not_found` 404, `permission` 403,
`exists`/`cancelled` 409, `too_large` 413, `busy` 429, `io`/timeout 502,
offline 503.

## Limits, caps, and cancellation

- Chunks are at most 64 KiB raw (base64 in JSON); one chunk is in flight at a
  time with sequence/ack framing. Default max file size is 100 MiB, configurable
  on the agent; downloads above it fail `too_large`, uploads are rejected at
  start or as soon as they exceed the limit.
- At most **one active streaming transfer per machine** and **four server-wide**
  (`maxActiveFileTransfers = 4`); extra requests get HTTP 429 `busy`.
- Uploads write temp `.roost-upload-*.tmp` (0600) in the destination directory,
  hash each chunk, sync and close, then send the staged hash. The server
  independently hashes the request body and compares size + SHA-256 before
  sending `file_commit`; only then does the agent commit (rename/link). Temp is
  removed on any error, cancel, oversize, checksum mismatch, agent disconnect,
  or server cancellation.
- `overwrite=false` uses `os.Root.Link(temp, dest)` at commit so an existing
  destination (including one created during the upload) is never replaced; the
  temp link is then removed. Filesystems without hardlink support return an
  explicit commit error rather than relaxing the guarantee. `overwrite=true`
  uses `os.Root.Rename` to replace atomically.
- Canceling (browser Cancel, closing the Files modal, client disconnect,
  maintenance enable for non-admin, disabling `file_transfer_allowed`, owner
  JWT expiry, agent reset/disconnect) cancels the transfer context and sends
  `file_cancel`; the agent stops and removes temp files. Maintenance
  terminates non-admin transfers and admins are unaffected. There is no resume
  after reconnect/restart.

## Security and paths

- Every path must be absolute and resolve inside a configured root; `..`,
  paths outside roots, and symlink escapes are rejected. All file operations
  use Go `os.Root` so symlink changes cannot escape a root.
- Upload `name` must be a single filename: empty, `.`, `..`, `/`, `\`, NUL and
  control characters are rejected. Windows reserved names are rejected by
  `os.Root`/OS.
- Operations use the agent user's permissions only — Roost does not elevate.
  Run the agent as an account that should have access to the configured roots.
- Server never caches/stages file data on disk; channels are bounded and
  payloads stay in memory. File content is never logged.
- Audit logs record metadata only (`machine`, `user`, `direction`, `path`,
  `size`, `result`); agent logs record metadata (`direction`, `path`, `size`,
  `result`). Paths may still be sensitive; review log access accordingly.

## Platform notes

- Linux/macOS roots are absolute POSIX paths; Windows roots are absolute drive
  paths with host separators. The list response returns `separator` and entries
  with full host-native paths; the UI displays them as text.
- `os.Root` handles platform path rules and symlink confinement; Windows builds
  are cross-compiled and should be smoke-tested on the target host.
- Expected `overwrite=false` no-clobber requires hardlink support; NTFS/ext4/
  APFS support it, FAT/exFAT may return an error.

## Troubleshooting

- `outside_roots` / "no transfer roots configured": configure at least one
  valid root via `-transfer-root`/`ROOST_TRANSFER_ROOTS`, **Configure transfer
  roots** on the machine page, or `roost-agent transfer-roots add <abs dir>`;
  ensure the requested path is under an effective root.
- `permission`: the agent user cannot read/write the root/path; adjust agent
  user permissions or choose an accessible root.
- `exists`: upload destination exists and overwrite was not checked; enable
  Overwrite explicitly if replacement is intended.
- `too_large`: raise `-transfer-max-bytes`/`ROOST_TRANSFER_MAX_BYTES` on the
  agent (and restart the agent) or choose a smaller file.
- `busy` (429): another transfer is active on that machine or four are active
  server-wide; wait or cancel the existing transfer.
- `checksum mismatch`: transfer was corrupted/aborted; nothing was committed for
  uploads and nothing was saved for downloads. Retry.
