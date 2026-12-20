# Agent File Transfer Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let an operator/admin list configured roots/directories, stat files, download files, and upload files on an opted-in machine through the dashboard, relaying 64 KiB chunks over the existing agent WebSocket with checksum verification, no server staging, and explicit root/symlink safety.

**Architecture:** Agent `fileManager` roots all operations in configured directories via Go `os.Root`, streams uploads to a 0600 temp file and commits only after server+agent SHA-256 match (`Link` for no-clobber / `Rename` for overwrite), and pre-hashes downloads before sending offset/seq chunks with per-chunk acks. Server hub adds reliable `SendWait` + per-transfer envelope channels; server HTTP endpoints (`/files`, `/files/stat`, `/files/download`, `/files/upload`) relay frames statelessly and enforce allowlist/auth/caps/lifecycle cancellation. Dashboard adds file modal + pure-JS incremental SHA-256 verification.

**Tech Stack:** Go 1.27 (stdlib `os.Root`, `crypto/sha256`, `net/http`, gorilla/websocket), embedded plain JS/CSS dashboard, Node only for JS syntax/SHA vector tests (not release path).

**Spec:** `docs/superpowers/specs/2026-12-20-agent-file-transfer-design.md`

## Global Constraints

- No default transfer roots; agent needs repeatable `-transfer-root` or path-list `ROOST_TRANSFER_ROOTS`; per-machine `file_transfer_allowed` defaults off in `control.json`; operator/admin only; viewer 403; disabled 403; offline 503.
- Limits: 64 KiB raw chunks (`transferChunkSize = 64 << 10`), default max file `100 << 20` via `-transfer-max-bytes`/`ROOST_TRANSFER_MAX_BYTES` (>0, invalid exits 2), one active streaming transfer per machine and 4 server-wide (`maxActiveFileTransfers = 4`, HTTP 429).
- Upload temp file 0600 in destination directory, sync, verify size/hash, commit via `os.Root.Link` + remove temp when `overwrite=false` (atomic no-clobber; error if unsupported/existing), `os.Root.Rename` when `overwrite=true`; remove temp on any error/cancel/disconnect; no server disk writes/staging.
- Root/path safety via `os.Root`; reject non-absolute, outside roots, `..`, symlink escapes; upload name rejects empty/`.`/`..`/`/`/`\`/NUL/control characters.
- No new Go dependencies, no cgo, no file content logging; audit only metadata (machine, user, direction, path, size, result). Protocol additive; existing endpoints/tests stay green.
- Dashboard works over plain HTTP LAN: pure-JS incremental SHA-256 (`web/static/sha256.js`) verifies download stream; CSP-safe DOM via `h()`; no inline scripts.

## Review Focus

- Path/policy: empty roots, requested path outside roots, `..`, symlink escaping root, directory vs file type, bad upload names, root path itself, missing root or permissions map to clear error codes/HTTP statuses; no operation escapes `os.Root`.
- Commit/atomicity: overwrite=false existing at start, existing created before commit (atomic `Link` fails), overwrite=true replace, temp removed on checksum mismatch/cancel/oversize/agent reset/disconnect; existing destination never clobbered when overwrite=false; checksum/size checked before final response or final download chunk.
- Protocol/backpressure: upload seq/ack/ready(seq 0)/staged/commit order; download meta pre-hash, seq/eof chunks, per-chunk ack; malformed/out-of-order/duplicate frames fail cleanly; bounded channel (4) and one chunk in flight; no server temp/content persistence; request/chunk timeouts/offline errors.
- Lifecycle/auth: `file_transfer_allowed` default false/persist/toggle; viewer 403; maintenance enable cancels non-admin transfers; disable allowlist cancels machine transfers; JWT expiry cancels; agent unregister/replace cancels and agent removes temp; caps 429; cancel sends `file_cancel`.
- Dashboard/checksum: pure-JS SHA matches Node crypto vectors/chunks; plain HTTP download verifies header digest before saving and rejects mismatch/incomplete; upload progress/cancel/overwrite checkbox off by default; disabled/offline states and manager-only buttons; no stale modal after disable.

---

### Task 1: Protocol file schemas, machine flag, and pure-JS SHA-256

**Files:**
- Modify: `internal/protocol/protocol.go`
- Create: `web/static/sha256.js`
- Create: `web/sha256.test.mjs`

**Interfaces:**
- Consumes: existing `Envelope`, `MachineView`, `Marshal`/`Decode`.
- Produces in `internal/protocol`:
  - Constants: `TypeFileList="file_list"`, `TypeFileListResult="file_list_result"`, `TypeFileStat="file_stat"`, `TypeFileStatResult="file_stat_result"`, `TypeFileDownloadStart="file_download_start"`, `TypeFileDownloadMeta="file_download_meta"`, `TypeFileDownloadChunk="file_download_chunk"`, `TypeFileUploadStart="file_upload_start"`, `TypeFileUploadChunk="file_upload_chunk"`, `TypeFileUploadDone="file_upload_done"`, `TypeFileUploadStaged="file_upload_staged"`, `TypeFileCommit="file_commit"`, `TypeFileAck="file_ack"`, `TypeFileDone="file_done"`, `TypeFileError="file_error"`, `TypeFileCancel="file_cancel"`.
  - Error code constants: `FileErrOutsideRoots="outside_roots"`, `FileErrNotFound="not_found"`, `FileErrExists="exists"`, `FileErrTooLarge="too_large"`, `FileErrPermission="permission"`, `FileErrInvalid="invalid"`, `FileErrIO="io"`, `FileErrCancelled="cancelled"`, `FileErrBusy="busy"`.
  - Types:
    ```go
    type FileListRequest struct { Path string `json:"path,omitempty"` }
    type FileEntry struct {
        Name string `json:"name"`; Path string `json:"path"`; IsDir bool `json:"is_dir,omitempty"`
        IsSymlink bool `json:"is_symlink,omitempty"`; Size int64 `json:"size,omitempty"`; Modified int64 `json:"modified,omitempty"`
    }
    type FileListResult struct {
        Path string `json:"path,omitempty"`; Parent string `json:"parent,omitempty"`; Separator string `json:"separator"`
        Roots []string `json:"roots,omitempty"`; Entries []FileEntry `json:"entries,omitempty"`; MaxBytes int64 `json:"max_bytes,omitempty"`
        Code string `json:"code,omitempty"`; Error string `json:"error,omitempty"`
    }
    type FileStatRequest struct { Path string `json:"path"` }
    type FileStatResult struct {
        Path string `json:"path,omitempty"`; Name string `json:"name,omitempty"`; IsDir bool `json:"is_dir,omitempty"`
        IsSymlink bool `json:"is_symlink,omitempty"`; Size int64 `json:"size,omitempty"`; Modified int64 `json:"modified,omitempty"`
        Code string `json:"code,omitempty"`; Error string `json:"error,omitempty"`
    }
    type FileDownloadStart struct { ID string `json:"id"`; Path string `json:"path"` }
    type FileDownloadMeta struct { ID, Path, Name, SHA256 string; Size, Modified int64 } // json: id,path,name,sha256,size,modified
    type FileDownloadChunk struct { ID string `json:"id"`; Seq uint64 `json:"seq"`; Data []byte `json:"data,omitempty"`; EOF bool `json:"eof,omitempty"` }
    type FileUploadStart struct { ID, Dir, Name string; Size int64; Overwrite bool } // json: id,dir,name,size,overwrite
    type FileUploadChunk struct { ID string `json:"id"`; Seq uint64 `json:"seq"`; Data []byte `json:"data"` }
    type FileUploadDone struct { ID string `json:"id"`; Size int64 `json:"size"` }
    type FileUploadStaged struct { ID, SHA256 string; Size int64 } // json id,sha256,size
    type FileCommit struct { ID string `json:"id"` }
    type FileAck struct { ID string `json:"id"`; Seq uint64 `json:"seq"` }
    type FileDone struct { ID, Path, SHA256 string; Size int64 } // json id,path,sha256,size
    type FileError struct { ID, Code, Message string } // json id,code,message
    type FileCancel struct { ID string `json:"id"` }
    ```
  - `MachineView.FileTransferAllowed bool \`json:"file_transfer_allowed"\``.
  - In `web/static/sha256.js`: `export function sha256Hex(bytes)` and `export function createSha256()` returning `{ update(bytes), hex() }` (incremental, repeatable `hex()` non-mutating, pure JS no deps).

- [ ] **Step 1: Write failing SHA vector test**

Create `web/sha256.test.mjs` using Node `node:assert` + `node:crypto` `createHash("sha256")`: helper `nodeHex(str)`; test vectors: `""`, `"abc"`, `"a".repeat(1000)`, binary bytes `0..255`, multi-block strings; compare `sha256Hex(TextEncoder.encode(...))` with Node; incremental `createSha256()` updated in chunk sizes `[1, 3, 7, 64, 65, 137]` equals one-shot; `hex()` twice returns same digest. Run `node web/sha256.test.mjs`; expected failure importing missing `sha256.js`.

- [ ] **Step 2: Implement SHA-256 module and protocol types**

Write `web/static/sha256.js` pure JS (32-bit `Math.imul` SHA-256 compression, 64-byte block buffering, bit-length padding for big inputs using `Math.floor(totalBits / 2^32)`/low bits; output 8 lowercase hex words). Implement all protocol constants/types/tags and `MachineView.FileTransferAllowed`. Run `node web/sha256.test.mjs` (PASS) and `go test ./internal/protocol ./...` compile check (`go test ./internal/protocol` has no tests; run `go test ./internal/server` for compile).

- [ ] **Step 3: Commit**

```bash
git add internal/protocol/protocol.go web/static/sha256.js web/sha256.test.mjs
git commit -m "feat(protocol): add file transfer schemas and incremental SHA-256"
```

---

### Task 2: Agent file manager, path safety, upload/download and CLI

**Files:**
- Create: `internal/agent/files.go`
- Create: `internal/agent/files_path.go`
- Create: `internal/agent/files_test.go`
- Modify: `internal/agent/agent.go`
- Modify: `cmd/agent/main.go`

**Interfaces:**
- Consumes: Task 1 protocol types; existing session `write` mutex closure; agent `Config`.
- Produces:
  - `Config.TransferRoots []string`, `Config.TransferMaxBytes int64`.
  - `const defaultTransferMaxBytes int64 = 100 << 20`, `const transferChunkSize = 64 << 10`.
  - `func ParseTransferMaxBytes(value string) (int64, error)` (integer > 0; empty/error/<1 error); `func NormalizeTransferRoots(roots []string) []string` (Abs+Clean, drop empty, dedupe preserving order).
  - `type fileManager struct { roots []string; maxBytes int64; write func(typ,id string,v any) error; mu sync.Mutex; transfers map[string]chan protocol.Envelope; closed bool }`
  - `func newFileManager(roots []string, maxBytes int64, write func(typ,id string,v any) error) *fileManager` (normalizes roots; `maxBytes<=0` uses default).
  - `func (m *fileManager) HandleList(env protocol.Envelope)` and `HandleStat(env)` (synchronous; decode request, write result with `env.ID`; session dispatches in goroutine).
  - `func (m *fileManager) StartDownload(env)` and `StartUpload(env)` (decode start, register transfer channel keyed ID, launch goroutine).
  - `func (m *fileManager) Dispatch(env)` (route envelope by ID to transfer channel, nonblocking/ignored if unknown/closed).
  - `func (m *fileManager) CloseAll()` (idempotent; close all transfer channels so goroutines cancel/clean temp; clear map).
  - Path helpers in `files_path.go`: `resolveRoot(requested string) (*os.Root, rel, rootPath string, err error)`; `validateTransferName(name string) error`; `fileErrorCode(err error) string` (maps `os.ErrNotExist`->not_found, `os.ErrPermission`->permission, `fs.ErrExist`->exists, "escapes"/outside->outside_roots, invalid args->invalid, else io).
  - CLI flags `-transfer-root` (repeatable, appends to env list split by `os.PathListSeparator`) and `-transfer-max-bytes` default `ROOST_TRANSFER_MAX_BYTES` or `104857600`; parse after `-status`/`-idle-helper` early returns; invalid max logs and exits 2.

**Agent behavior:**
- Session (`agent.session`): create `files := newFileManager(a.cfg.TransferRoots, a.cfg.TransferMaxBytes, write)`; `defer files.CloseAll()`; in read-loop switch add: `TypeFileList` → `go files.HandleList(env)`, `TypeFileStat` → `go files.HandleStat(env)`, `TypeFileDownloadStart` → `files.StartDownload(env)`, `TypeFileUploadStart` → `files.StartUpload(env)`, `TypeFileUploadChunk`/`TypeFileUploadDone`/`TypeFileCommit`/`TypeFileAck`/`TypeFileCancel` → `files.Dispatch(env)`.
- List: empty path returns `FileListResult{Path:"", Separator:string(filepath.Separator), Roots: roots, MaxBytes: max}`; non-empty path must resolve inside root; `root.Open(rel)`, verify directory; `File.ReadDir(-1)`; entries sorted dirs first then case-insensitive name; each entry `root.Lstat(filepath.Join(rel,name))` to set `IsSymlink/IsDir/Size/Modified`, `Path = filepath.Join(rootPath, rel, name)`; `Parent` empty at root/roots or parent absolute path; errors encoded in `Code/Error` with `Path` preserved.
- Stat: resolve root, `root.Lstat(rel)`; fill result fields; errors `Code/Error`. No content reads.
- Download goroutine: resolve root, `root.Open(rel)`, stat must be regular file and `size <= maxBytes`; if dir/invalid -> invalid; compute SHA-256 by streaming full file first (open/read/seek or second open) then send `TypeFileDownloadMeta{ID,Path,Name:filepath.Base(requested),Size,Modified:info.ModTime().Unix(),SHA256:hex}`; read chunks up to `transferChunkSize`; seq starts at 1; final chunk has `EOF=true` (for zero-size file send one empty `Data` chunk seq 1 EOF=true); send each via `write` and wait matching `TypeFileAck` or `TypeFileCancel`/channel closed; on error after meta send `FileError{ID,Code,Message}`; cleanup map on exit; log metadata (`slog.Info/Warn("file transfer", "direction", "download", "path", requested, "size", size, "result", ...)`; never content).
- Upload goroutine: resolve root for `Dir`; ensure dir inside root and is directory; `validateTransferName(Name)`; check destination `root.Lstat(destRel)`: exists and `!Overwrite` -> `FileError{Code:exists}`; declared `Size > maxBytes` -> `too_large`; create temp `.roost-upload-<16 hex>.tmp` in same dir via `root.OpenFile(tempRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)`; send ready `TypeFileAck{ID,Seq:0}`; loop receive from channel: `FileUploadChunk` requires `Seq == expected` (start 1), write+hash, total>max -> `too_large`, send `FileAck{ID,Seq:Seq}`, expected++; on `FileUploadDone`: require `total == req.Size` when req.Size>=0 and `total == done.Size`; sync+close temp; send `FileUploadStaged{ID,SHA256:hex,Size:total}`; then wait next envelope: `FileCommit` -> if Overwrite `root.Rename(tempRel,destRel)` else `root.Link(tempRel,destRel)` then `root.Remove(tempRel)` (map link existing/unsupported errors; remove temp best effort), send `FileDone{ID,Path:filepath.Join(rootPath,destRel),SHA256:hex,Size:total}`, log ok, return; `FileCancel`/closed -> remove temp, return without done; any error -> close/remove temp, send `FileError{ID,Code,Message}`, log metadata; unknown/out-of-order frame -> error invalid/cancel; ensure temp removed on all non-committed paths and overwrite=false never replaces existing destination.
- `CloseAll` closes channels under lock; goroutines clean temp; `Dispatch` after closed ignores; malformed list/stat decode sends result with code invalid/error.

- [ ] **Step 1: Write failing agent tests**

Create `internal/agent/files_test.go` using temp dirs and captured writer channel (`frames chan protocol.Envelope` or mutex slice; helper `nextFrame(t, typ)` decode):
- `TestParseTransferMaxBytesAndRoots`: valid `"1024"`->1024; `"0"`, `"-1"`, `"bad"`, `""` error; roots normalize to absolute cleaned dedup preserving order; empty roots empty.
- `TestFileListRootsAndDirectory`: root with `sub/`, `a.txt` (content), `link` symlink to outside temp file; empty path result roots/separator/max; list root entries dirs first, `a.txt` size/content metadata, link IsSymlink; list sub path parent root; stat file/dir; list missing -> not_found; outside path `filepath.Join(root,"..","x")`, absolute outside, symlink path -> outside_roots/not_found as expected (resolveRoot returns no root for outside; symlink path inside root but root.Open/Lstat escape -> outside_roots).
- `TestFileUploadCommitChecksumAndAtomicNoClobber`: start upload `dir=root,name=out.bin,size=11,overwrite=false`; expect ack seq0; send chunk seq1 "hello "; expect ack seq1; chunk seq2 "world" seq2 ack; upload_done size11; expect `FileUploadStaged` sha256("hello world") size11; send `FileCommit`; expect `FileDone` path size sha; file content matches; mode 0600 or readable; no temp files remain; overwrite=false into existing dest -> `FileError{exists}` and existing content intact; overwrite=true replaces; create dest file after start before commit with overwrite=false -> commit `FileError{exists}`, dest content preserved, temp removed; oversize declared size -> too_large before ack? expect `FileError{too_large}`; actual stream >max -> too_large/temp removed; `FileCancel` during chunks -> temp removed; channel close/`CloseAll` -> temp removed; invalid name `"../x"`/`"a/b"`/`"a\\b"`/`"."` -> invalid.
- `TestFileDownloadFlowAndCancel`: file `"hello world"`; start download; expect meta size 11 sha; expect chunk seq1 EOF true data; send ack seq1; wait transfer ends (no more frames); large file >64KiB produces multiple chunks seq 1..N with final EOF; zero-byte file sends empty EOF chunk; file > max -> FileError too_large; dir path -> invalid; outside root -> outside_roots; cancel after meta/chunk -> no further chunks and no error/done; `FileError` on read? skip.
- `TestFileListStatHandlersAndDispatch`: call HandleList/HandleStat with envelope IDs; result envelope ID matches and decodes; Dispatch unknown ID ignored; CloseAll idempotent.
- `TestFileManagerLogsMetadataOnly`: capture slog JSON buffer; upload content `"SECRET_FILE_CONTENT"`; after done assert buffer contains `"file transfer"`, direction upload, path name, size, result ok, and not `SECRET_FILE_CONTENT`.

- [ ] **Step 2: Run tests to verify RED**

Run: `go test ./internal/agent -run 'TestParseTransfer|TestFile' -v`
Expected: compile errors/undefined types/functions.

- [ ] **Step 3: Implement files_path.go, files.go, agent session wiring and CLI**

Implement per behavior above. Use `os.Root` for all file ops; resolve roots via `filepath.Rel` rejecting `..`/absolute; use `filepath.Separator`, `filepath.ToSlash` not needed; upload temp name via crypto/rand hex; `sha256.New`; `io.CopyBuffer` or 64KiB reads; close files/roots/remove temp on all exits. Add flags/config in `cmd/agent/main.go` and `internal/agent/agent.go`. Keep `-status` unaffected by transfer config validation (parse after early returns like smart interval).

- [ ] **Step 4: Run agent tests and cross-builds**

Run `go test ./internal/agent`, then:
```bash
GOOS=linux GOARCH=arm GOARM=7 go build -o /dev/null ./cmd/agent
GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/agent
GOOS=darwin GOARCH=arm64 go build -o /dev/null ./cmd/agent
```
Expected: PASS/ok; help shows `-transfer-root`, `-transfer-max-bytes`.

- [ ] **Step 5: Commit**

Run `gofmt -w internal/agent cmd/agent && make check`, then:
```bash
git add internal/agent/files.go internal/agent/files_path.go internal/agent/files_test.go internal/agent/agent.go cmd/agent/main.go
git commit -m "feat(agent): implement rooted file transfer with checksum commits"
```

---

### Task 3: Server allowlist, transfer registry, reliable hub relay and agent reset hook

**Files:**
- Modify: `internal/server/store.go`
- Modify: `internal/server/hub.go`
- Create: `internal/server/hub_file.go`
- Create: `internal/server/file_registry.go`
- Modify: `internal/server/server.go`
- Modify: `internal/server/store_test.go`
- Create: `internal/server/files_test.go`

**Interfaces:**
- Consumes: Task 1 protocol; existing `Hub.Send`, `agentConn`, `Server`, `Machine`, `Role`.
- Produces:
  - `Machine.FileTransferAllowed bool \`json:"file_transfer_allowed,omitempty"\``; `Store.SetFileTransferAllowed(id string, allowed bool) (bool, error)`; `machineView` sets `FileTransferAllowed: m.FileTransferAllowed`; `handleMachinePatch` accepts optional `terminal_allowed` and `file_transfer_allowed` pointers (at least one required; 400 otherwise; applies each non-nil; responds view).
  - `file_registry.go`: `const maxActiveFileTransfers = 4`; `var ErrFileTransferBusy = errors.New("machine already has an active transfer")`, `ErrTooManyFileTransfers = errors.New("too many active file transfers")`; `type fileRegistry` with `Reserve(parent context.Context, id, machineID, username string, role Role, expires time.Time) (context.Context, error)` (per-machine 1 + global 4; context with cancel/deadline=expires), `Release(id)`, `Cancel(id)`, `CancelMachine(machineID)`, `CancelNonAdmin()`, `Count()`; Server has `files *fileRegistry` initialized in `New`.
  - `hub.go`: add `fileChannels map[string]chan protocol.Envelope` (buffered 4) initialized; `onAgentReset func(string)` + `SetOnAgentReset(func(string))`; call reset callback (outside lock) when Register replaces/registers a machine and when Unregister wins, and use helper to remove stale terminal as already; Server New sets callback to `func(id){ s.files.CancelMachine(id) }`.
  - `hub_file.go`: `func (h *Hub) RegisterFileChannel(id string) chan protocol.Envelope`, `UnregisterFileChannel(id)`, `deliverFileEnvelope(env protocol.Envelope)`, `SendWait(ctx, machineID, msg []byte) error`, `RequestFileList(ctx, machineID, path string, ttl time.Duration) (protocol.FileListResult, error)`, `RequestFileStat(ctx, machineID, path string, ttl time.Duration) (protocol.FileStatResult, error)` (uses newRequestID + channel + SendWait/`Send`? use `SendWait(ctx,...)`; waits ctx/timer/envelope; validates response type; maps missing agent to `ErrAgentOffline`).
  - `agentReader` switch add file response/frame types (`TypeFileListResult`, `TypeFileStatResult`, `TypeFileDownloadMeta`, `TypeFileDownloadChunk`, `TypeFileAck`, `TypeFileUploadStaged`, `TypeFileDone`, `TypeFileError`) calling `s.Hub.deliverFileEnvelope(env)`.

**Behavior:**
- `SendWait`: returns `ErrAgentOffline` if no agent; selects send to `ac.send` vs `ac.done` vs `ctx.Done`; never drops.
- `deliverFileEnvelope`: finds channel by `env.ID`; nonblocking send (cap 4; protocol keeps one chunk in flight; slow consumer drops excess — consumer detects missing/seq or timeout).
- `fileRegistry`: Reserve checks `byMachine[machineID]` and `len(active)>=4`; stores entry with cancel and returns `context.WithDeadline(parent, expires)` when expires nonzero else WithCancel; Release invokes cancel and deletes; Cancel/CancelMachine/CancelNonAdmin collect cancel funcs under lock, call outside lock; idempotent.
- `handleMaintenance`: when enabling also `s.files.CancelNonAdmin()`.
- `handleMachinePatch`: apply selected fields; if `req.FileTransferAllowed != nil && !*req.FileTransferAllowed` call `s.files.CancelMachine(id)` after successful store update. Perform store update atomically? sequential Set methods; if machine missing return 404; error 500.

- [ ] **Step 1: Write failing store/hub/registry tests**

Add `internal/server/files_test.go` (and store persistence test in `store_test.go`):
- `TestStoreFileTransferAllowedDefaultAndPersist`: new machine false; Set true; reopen store from disk -> true; older JSON without field false.
- `TestMachinePatchFileTransferAllowed`: handler PATCH `{"file_transfer_allowed":true}` returns view true and store true; empty `{}` 400; terminal patch still works; switching false cancels a reserved transfer context for that machine (call `ctx, _ := srv.files.Reserve(...)`, PATCH false, wait `<-ctx.Done()`).
- `TestFileRegistryCapsAndCancel`: Reserve 4 different machines succeeds, 5th `ErrTooManyFileTransfers`; second same machine `ErrFileTransferBusy`; Release frees; CancelNonAdmin cancels operator contexts not admin; CancelMachine cancels only matching; cancel contexts close promptly.
- `TestHubSendWaitAndFileChannels`: seed fake agent `ac` with send channel; `SendWait(ctx,"m1",msg)` delivers; fill ac.send to capacity then SendWait with short ctx deadline returns ctx.Err; offline returns ErrAgentOffline; `RegisterFileChannel("t1")`, `deliverFileEnvelope(Envelope{ID:"t1"...})` received, unknown ignored, unregister stops; `RequestFileList`/`RequestFileStat`: fake agent goroutine reads `ac.send`, decodes request, calls `deliverFileEnvelope` result; assert decoded path/roots/entries/error; unknown/no response with 50ms ttl returns timeout error.
- `TestHubAgentResetCallback`: `SetOnAgentReset` records IDs; Unregister calls with machine ID; Register replacement calls with machine ID (use server WS fake agent or override Register? Hub.Register requires conn; can use `httptest`? Simpler test through `New(store)` server fake agent reconnect as in terminal test: reserve transfer ctx via srv.files.Reserve; close/replace fake agent; ctx canceled). Add server subtest using new WSTest env/fake agent.
- `TestMaintenanceCancelsNonAdminFileTransfers`: `srv.files.Reserve` operator + admin; POST maintenance enable with admin cookie; operator ctx done, admin ctx not done.

- [ ] **Step 2: Run tests to verify RED**

Run `go test ./internal/server -run 'TestStoreFileTransfer|TestMachinePatchFileTransfer|TestFileRegistry|TestHubSendWait|TestHubAgentReset|TestMaintenanceCancelsNonAdmin' -v`
Expected: compile/undefined failures.

- [ ] **Step 3: Implement store field/methods, patch/maintenance, hub relay, registry**

Implement exact interfaces/behavior above. Keep existing terminal cleanup in Register/Unregister; add reset callback after unlock; `New(store)` initializes files registry and callback. Ensure no deadlock calling cancel callbacks outside registry/lock.

- [ ] **Step 4: Run tests and commit**

Run `gofmt -w internal/server && go test ./internal/server -run 'TestStoreFileTransfer|TestMachinePatchFileTransfer|TestFileRegistry|TestHub|TestMaintenanceCancelsNonAdmin' -v && make check`. Commit:
```bash
git add internal/server/store.go internal/server/hub.go internal/server/hub_file.go internal/server/file_registry.go internal/server/server.go internal/server/store_test.go internal/server/files_test.go
git commit -m "feat(server): add file transfer allowlist, registry and hub relay"
```

---

### Task 4: Server HTTP file endpoints (list/stat/download/upload), security and audit

**Files:**
- Create: `internal/server/files_http.go`
- Modify: `internal/server/server.go` (routes)
- Modify: `internal/server/authorization_test.go`
- Create: `internal/server/files_http_test.go`

**Interfaces:**
- Consumes: Task 3 Hub/registry/store; Task 1 protocol.
- Produces:
  - Routes (operate): `GET /api/machines/{id}/files`, `GET /api/machines/{id}/files/stat`, `GET /api/machines/{id}/files/download`, `PUT /api/machines/{id}/files/upload`.
  - `func (s *Server) fileMachine(w http.ResponseWriter, r *http.Request) (Machine, bool)` (404 not found, 403 `file transfer is disabled for this machine`, 503 `machine offline`).
  - `func writeFileError(w http.ResponseWriter, code, message string)` maps: outside_roots/invalid→400, not_found→404, permission→403, exists→409, too_large→413, busy→429, cancelled→409, io/default→502; JSON `{"error": message, "code": code}`.
  - `func waitFileEnvelope(ctx context.Context, ch <-chan protocol.Envelope, timeout time.Duration) (protocol.Envelope, error)`.
  - Audit helper logs metadata: `slog.Info/Warn("file transfer", "machine", id, "user", username, "direction", direction, "path", path, "size", size, "result", result)`; never content or data.

**Handler behavior:**
- List/stat: parse query `path`; call `Hub.RequestFileList/Stat` with 5s timeout; map errors (offline 503, timeout 502); if result.Code/Error nonempty -> `writeFileError`; success `writeJSON` with result.
- Download:
  - Validate machine; path query required nonempty else 400; transferID := newRequestID(); reserve `s.files.Reserve(r.Context(), transferID, id, usernameFrom(...), role, sess.ExpiresAt)` (get sess via sessionFrom); errors 429; `defer s.files.Release(transferID)`; register file channel id and defer unregister; `completed := false`; defer if !completed call `cancelFileTransfer(machineID, transferID)` (best-effort `SendWait` with 1s background timeout to send `FileCancel`, ignore errors; log audit result "cancelled"/"error" once with path/size).
  - `SendWait` start `FileDownloadStart{ID,Path}`; wait meta/error (10s; ctx cancel -> return); if `FileError` decode -> `writeFileError`; expect `FileDownloadMeta`; set headers `Content-Type: application/octet-stream`, `Content-Length` meta.Size, `Content-Disposition` via `mime.FormatMediaType("attachment", map[string]string{"filename": meta.Name})` (fallback `attachment`), `X-Roost-SHA256: meta.SHA256`; write 200; loop:
    - wait envelope (ctx/ch/30s chunk timeout); `FileError` -> return (log error); `FileDownloadChunk` decode; check `Seq == expectedSeq` (start 1), `len(data)` bounds; update server hasher/count (count+len > meta.Size -> error); if `EOF`: verify count==meta.Size && hex(hash)==strings.ToLower(meta.SHA256); if mismatch return **without writing final chunk** (response incomplete; log error); else write final data (if nonempty), flush if `http.Flusher`, send ack via `SendWait` (short ctx? use request ctx) `FileAck{ID,Seq}`, `completed=true`, log success, return. For non-EOF: write data; on write error return (defer cancels); flush; send ack; `expectedSeq++`.
  - `write` errors/ctx done abort; never writes JSON after headers.
- Upload:
  - Validate machine; query `dir` required (400), `name` required (400), `overwrite` parse `""`/`"false"`/`"0"` false, `"true"`/`"1"` true else 400; transferID; reserve (429); register channel; defer release/unregister/cancel-on-incomplete; send `FileUploadStart{ID,Dir,Name,Size:r.ContentLength,Overwrite}` via `SendWait`; wait ready `FileAck{Seq:0}` / `FileError` (10s); error -> `writeFileError`; read body via 64KiB buffer: for each n>0 update server hasher/total (if total exceeds some? agent enforces max; server can let), seq++, copy chunk, `SendWait` `FileUploadChunk`, wait ack matching seq / error (30s); if body read error (not EOF) -> cancel/return; on `io.EOF` send `FileUploadDone{ID,Size:total}`, wait `FileUploadStaged` or `FileError` (10s); verify staged.Size==total && strings.EqualFold(staged.SHA256, serverHashHex); mismatch -> `writeFileError(w, FileErrIO, "checksum mismatch")` and send cancel (defer covers), return; send `FileCommit{ID}`; wait `FileDone` or `FileError` (10s); verify done.Size/sha/path sane; respond 200 JSON `{"path": done.Path, "size": done.Size, "sha256": done.SHA256}`; completed=true; log success.
  - Cancel/timeout anywhere sends `FileCancel` via deferred cancel helper; client abort context triggers cancellation.
- Authorization test: `newAuthTestServer` also calls `SetFileTransferAllowed(m.ID,true)`; add routes to matrix: list, stat, download (`?path=x`), upload (`PUT ...?dir=x&name=a`, body `hello`) — operator/admin non-401/403, viewer 403, unauth 401. (Handlers may return 503 offline in matrix; acceptable allowed.)
- Tests (`files_http_test.go`): helper `newFileHTTPEnv(t)` creates store/machine, terminal? file allowed true, fake agent WS + operator cookie; fake agent helpers `sendAgent(ws, type,id,v)` and `readAgentEnv`.
  - `TestFileHTTPListAndStat`: agent responds to file_list/file_stat; HTTP list empty path and path; decode; error mapping outside_roots 400/not_found 404; machine file flag false 403, offline 503; viewer 403/unauthenticated 401 (auth matrix covers).
  - `TestFileHTTPDownload`: fake agent reads download start, sends meta+chunk; HTTP client gets body/headers; agent sees ack; verify `Content-Length`, `Content-Disposition`, `X-Roost-SHA256`; mismatch test: send wrong meta sha or corrupt data final; HTTP read fails/incomplete and agent gets `FileCancel`/handler logs error; request context cancel test: client cancels before/during stream -> agent gets `FileCancel`.
  - `TestFileHTTPUpload`: fake agent protocol loop (start -> ack0; chunks -> collect/ack seq; done -> compute/send staged; commit -> send done); HTTP PUT body `hello world` -> 200 JSON path/size/sha; agent saw query dir/name/overwrite/size; overwrite=true query forwarded; too_large error at start -> 413; checksum mismatch staged -> 502 and agent gets cancel; invalid JSON query/overwrite -> 400; missing dir/name -> 400.
  - `TestFileHTTPCapsAndLifecycle`: reserve 4 transfers globally via srv.files.Reserve then upload request -> 429; same machine busy -> 429; active upload with blocking body/pipe triggers maintenance enable -> context cancel and agent gets FileCancel; disable allowlist cancels; short JWT expiry (srv.Auth.ttl small cookie) cancels; agent disconnect cancels; ensure handler returns/cleanup (don't hang; use timeouts).
  - `TestFileAuditLogsMetadataOnly`: replace slog default JSON buffer; complete upload with content `"BODY_SECRET"`; assert `file transfer` log has machine/user/direction/path/size/result and no `BODY_SECRET`; download similarly no content.

- [ ] **Step 1: Write failing tests** (above)
- [ ] **Step 2: Run RED** `go test ./internal/server -run 'TestFileHTTP' -v`
- [ ] **Step 3: Implement routes/handlers/helpers**
- [ ] **Step 4: Run `go test ./internal/server`, `make check`, commit**
```bash
git add internal/server/files_http.go internal/server/server.go internal/server/authorization_test.go internal/server/files_http_test.go
git commit -m "feat(server): add authenticated file transfer HTTP endpoints"
```

---

### Task 5: Dashboard file browser, upload/download/progress/cancel and checksum verification

**Files:**
- Modify: `web/static/app.js`
- Modify: `web/static/styles.css`

**Interfaces:**
- Consumes: Task 1 `sha256.js` (`createSha256`); Task 2/4 HTTP endpoints/allowlist fields.
- Produces:
  - At top of `app.js`: `import { createSha256 } from "./sha256.js";`
  - API helpers: `fileList(id, path="")`, `fileStat(id, path)`, `setFileTransferAllowed(id, allowed)` (PATCH body `{file_transfer_allowed: allowed}`).
  - Global `activeFilesModal` state + `closeFilesModal()` (aborts active download/upload, closes modal, clears refs); called from route() and when allowlist disabled/poll notices disabled.
  - `openFilesModal(machineId)` file browser UI described below.

**UI behavior:**
- Detail page (manager only): `Allow file transfer` / `Disable file transfer` button (calls PATCH, updates state, closes modal when disabled) and `Browse files` button disabled when `!file_transfer_allowed` (`File transfer disabled`) or offline (`Machine offline`) with titles; update in poll using `m.file_transfer_allowed` and `m.online`. Viewer sees neither.
- Files modal header "Files · <name>" + Close; toolbar Up/Refresh, current path (or "Roots"), error/status line.
- Roots view (`path=""`): buttons for each root path from list result; click loads that directory. Directory view: Up disabled at root? If `list.parent` empty then Up returns roots; Refresh reloads current path; entries table `.files-table` columns Name (dir button opens path, file name button calls `fileStat` and shows details in status area with name/path/size/modified/symlink), Size (`fmtBytes`), Modified (`new Date(modified*1000).toLocaleString()`), Download button for non-dir files. Row title includes path. Empty dir shows muted "Empty directory".
- Upload controls when in a directory (`path` non-empty): file input, overwrite checkbox (default unchecked), Upload button (disabled while no file/uploading/at roots), Cancel button visible while upload active; progress bar width `%` from `xhr.upload.onprogress`; XHR `PUT /api/machines/{id}/files/upload?dir=...&name=file.name&overwrite=true|false` with body File; on load parse JSON; 2xx -> status `Uploaded <fmtBytes(size)> · SHA-256 <prefix>…` and refresh list; else show JSON error/status; onerror/onabort status; abort clears active upload; cleanup progress on finish. No upload from roots view.
- Download: button starts fetch `GET .../files/download?path=...` with AbortController; disable other downloads; status progress bar using Content-Length; read `response.body.getReader()`, `const hasher = createSha256()`, update hasher per Uint8Array chunk, accumulate chunks ArrayBuffer/Blob, update progress; if !response.ok parse JSON error; require `X-Roost-SHA256`; at EOF `const actual = hasher.hex(); if (actual !== expected.toLowerCase()) throw new Error("checksum mismatch")`; create Blob from chunks, trigger `<a download=entry.name>` object URL click and revoke; status `Downloaded <size> · checksum verified`; Cancel aborts controller -> status cancelled and no save; errors show message no save. Modal close cancels active fetch/XHR.
- CSP-safe `h()`; add styles `.file-toolbar`, `.files-table`, `.file-actions`, `.progress`/`.progress-bar`, `.file-status`; keep modal readable/responsive.

- [ ] **Step 1: Implement API helpers, files modal, actions and styles**

Edit `web/static/app.js` and `web/static/styles.css` per behavior; ensure no inline HTML event handlers/innerHTML.

- [ ] **Step 2: Static verification**

Run:
```bash
node --check web/static/app.js
node web/sha256.test.mjs
go test ./web ./internal/server
```
Expected: PASS.

- [ ] **Step 3: Headless Chrome smoke**

Local server/agent built from tree; temp dir `ROOT` and test file; create machine, PATCH both allowlists true; start agent with `-transfer-root ROOT -transfer-max-bytes ... -no-update -smart-interval 0`. Puppeteer (Chrome path/tools visual node_modules):
1. Login, detail, click Allow file transfer then Browse files; roots view shows ROOT; click root; listing shows test file.
2. Upload a local temp file via hidden input `uploadFile(tmpUpload)`; wait progress/status Uploaded/row appears; verify content on disk under ROOT and no `.roost-upload-*` temp left.
3. Upload same filename again with overwrite unchecked -> error exists, existing file unchanged; check overwrite and upload succeeds with new content.
4. Download file via UI; enable CDP download path; wait status contains checksum verified and downloaded file equals content; force `crypto.subtle` unavailable isn't needed because implementation uses pure JS; optionally evaluate sha256 module context.
5. Close modal; confirm no leftover active requests/server temp; verify disabled/file transfer UI off state maybe toggle off and button disabled.

- [ ] **Step 4: Commit**

```bash
git add web/static/app.js web/static/styles.css
git commit -m "feat(dashboard): add file browser with checksum-verified transfers"
```

---

### Task 6: ADR-0018, operator docs, AGENTS/ROADMAP and final checks

**Files:**
- Modify: `docs/adr/0018-agent-file-transfer.md`
- Create: `docs/file-transfer.md`
- Modify: `AGENTS.md`
- Modify: `ROADMAP.md`

**Content requirements:**
- ADR-0018: `- Status: Accepted`, updated date 2026-12-20; replace Proposed with final decisions: allowlist default off; repeatable roots/env/no default; 64KiB chunks/100MiB default max; list/stat/download/upload/cancel; temp+sync+SHA-256 server/agent compare+`os.Root.Link`/`Rename` commit; `os.Root` path safety/upload name rules; HTTP endpoints/status codes; active transfer registry caps 1 per machine/4 global; maintenance/allowlist-disable/JWT-expiry/agent reset cancellation; pure-JS browser SHA-256 verification on HTTP LAN; no server staging/content logging; audit metadata only; no resume/dir recursion/delete/mkdir etc. Update consequences/alternatives.
- `docs/file-transfer.md`: operator guide — enabling per-machine allowlist and role behavior; configuring roots (`-transfer-root` repeatable / `ROOST_TRANSFER_ROOTS` path list; empty roots unusable), max bytes; UI workflow; HTTP API endpoints/query/example curl; SHA-256/checksum verification; overwrite/no-clobber `Link` hardlink caveat; limits/caps/429; cancellation/lifecycle; audit/logging (metadata only); path/symlink security/`os.Root`; Windows/Linux/macOS notes/reserved names; troubleshooting error codes; no server staging.
- `AGENTS.md`: architecture bullet for file transfer (allowlist, rooted file manager, chunk protocol, endpoints, caps/lifecycle, pure-JS checksum), current status note, ADR index row 0018 -> Accepted, dependency note no new deps.
- `ROADMAP.md`: mark `Agent file transfer` `[x]` summary (allowlist/roots/`os.Root`, chunk relay, upload commit/checksum, atomic overwrite policy, caps/cancel lifecycle, UI + JS SHA-256; ADR-0018).

- [ ] **Step 1: Update docs**
- [ ] **Step 2: Final verification** run `git diff --check`, `make check`, `node --check web/static/app.js`, `node web/sha256.test.mjs`, `go test ./internal/server -run 'TestFile|TestHub.*File' -v`, cross-builds server armv7 + agent linux armv7/windows/darwin; grep roadmap `[x]`/ADR Accepted.
- [ ] **Step 3: Commit**
```bash
git add docs/adr/0018-agent-file-transfer.md docs/file-transfer.md AGENTS.md ROADMAP.md
git commit -m "docs: document agent file transfer and update roadmap"
```

---

## Final verification

- `make check` and `node --check web/static/app.js`/`node web/sha256.test.mjs` green on final tree.
- Cross-builds: server `linux/arm` GOARM=7; agent linux armv7, windows amd64, darwin arm64.
- Headless smoke covers allowlist toggle, roots/list/stat, upload overwrite/no-clobber/progress, download checksum verification, temp cleanup, close/cancel.
- Review paths/atomic no-clobber/caps/lifecycle/no content logging for security and memory bounds; no server temp files or content in logs.
