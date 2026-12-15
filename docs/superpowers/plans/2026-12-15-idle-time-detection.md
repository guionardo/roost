# Idle Time Detection Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Report user idle time from the agent and show active/inactive/unknown state in the Roost dashboard, with 1–7 day history left to Grafana.

**Architecture:** The agent collects idle seconds best-effort during the normal metrics tick: `github.com/lextoumbourou/idle` on Linux/macOS, a small WTS-based active-console query on Windows, and `-1` (unknown) on any failure. The existing `Metrics.IdleSeconds` field and `roost_idle_seconds` Prometheus gauge carry the value unchanged; the embedded JS dashboard derives the current state (active < 300 s, inactive ≥ 300 s, otherwise unknown), and Grafana derives history/active-time panels from the gauge.

**Tech Stack:** Go 1.27.5, `github.com/lextoumbourou/idle v1.0.1`, `golang.org/x/sys/windows` (WTS lazy DLL), plain HTML/JS embedded dashboard, Prometheus/Grafana ConfigMap.

**Spec:** `docs/superpowers/specs/2026-12-15-idle-time-detection-design.md`

## Global Constraints

- No cgo; Linux ARMv7 server build stays clean; agent cross-builds for linux amd64/armv7, darwin amd64/arm64, windows amd64.
- Server RSS budget < 50 MB; no server-side activity history or new API endpoints.
- Threshold is fixed at 300 seconds (`< 300` active, `>= 300` inactive); `-1`/missing = unknown.
- Collection uses a 2-second context timeout, never blocks metrics, and never guesses active on error.
- Agent dependency budget update (idle module + purego/dbus/xgb) must be recorded in ADR-0010 and `AGENTS.md`.
- No keystroke/window capture; only aggregate idle seconds leave the host.

## Review Focus

1. **Linux agent running as a systemd service without desktop environment:** must return unknown (`-1`), not active; never panic/hang. Verified by injected provider error/timeout tests and `idle.ErrUnsupported` path.
2. **Windows agent in session 0:** must query the active console session via WTS, not `GetLastInputInfo` of its own session; invalid/no session returns unknown. Verified by `parseWTSIdle` tests and Windows cross-build/CI compile.
3. **Hung OS provider:** must finish within the 2-second timeout and still send metrics with `-1`. Verified by the timeout unit test.
4. **Offline or old agent / negative idle:** dashboard must show `unknown` and Prometheus must omit the series. Verified by server metric test and visual check with an offline machine.
5. **Grafana unknown gaps:** unknown periods must not appear as active; panels use missing series as gaps and document that active-time % covers known samples only. Verified by JSON validity check and manual live query check.

---

### Task 1: Agent idle collector and OS backends

**Files:**
- Modify: `go.mod`, `go.sum` (add `github.com/lextoumbourou/idle v1.0.1`)
- Create: `internal/agent/activity.go`
- Create: `internal/agent/activity_unix.go`
- Create: `internal/agent/activity_windows.go`
- Create: `internal/agent/activity_other.go`
- Create: `internal/agent/wtsinfoex.go`
- Test: `internal/agent/activity_test.go`
- Test: `internal/agent/wtsinfoex_test.go`
- Modify: `docs/adr/0010-activity-detection.md`
- Modify: `AGENTS.md` (dependency allow-list only)

**Interfaces:**
- Consumes: nothing new from other tasks.
- Produces:
  - `func collectIdleSeconds(ctx context.Context) float64` (package `agent`) — returns idle seconds or `-1` on error/timeout/negative.
  - `func platformIdle(ctx context.Context) (time.Duration, error)` (OS-specific files).
  - `func parseWTSIdle(buf []byte) (time.Duration, error)` (pure decoder used by Windows).
  - Test seam: package vars `idleTimeout = 2 * time.Second` and `getIdle = platformIdle` in `activity.go`.

- [ ] **Step 1: Add the dependency**

Run:
```bash
go get github.com/lextoumbourou/idle@v1.0.1
go mod tidy
```
Expected: `go.mod` has `github.com/lextoumbourou/idle v1.0.1` as a direct require; `go.sum` updates; no cgo added.

- [ ] **Step 2: Write the failing tests**

Create `internal/agent/activity_test.go`:
```go
package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCollectIdleSeconds(t *testing.T) {
	oldGet, oldTimeout := getIdle, idleTimeout
	t.Cleanup(func() { getIdle, idleTimeout = oldGet, oldTimeout })
	idleTimeout = time.Second

	getIdle = func(context.Context) (time.Duration, error) { return 125 * time.Second, nil }
	if got := collectIdleSeconds(context.Background()); got != 125 {
		t.Fatalf("got %v, want 125", got)
	}

	getIdle = func(context.Context) (time.Duration, error) { return 0, errors.New("unsupported") }
	if got := collectIdleSeconds(context.Background()); got != -1 {
		t.Fatalf("error got %v, want -1", got)
	}

	getIdle = func(context.Context) (time.Duration, error) { return -3 * time.Second, nil }
	if got := collectIdleSeconds(context.Background()); got != -1 {
		t.Fatalf("negative got %v, want -1", got)
	}
}

func TestCollectIdleSecondsTimeout(t *testing.T) {
	oldGet, oldTimeout := getIdle, idleTimeout
	t.Cleanup(func() { getIdle, idleTimeout = oldGet, oldTimeout })
	idleTimeout = 20 * time.Millisecond
	getIdle = func(ctx context.Context) (time.Duration, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}

	start := time.Now()
	if got := collectIdleSeconds(context.Background()); got != -1 {
		t.Fatalf("timeout got %v, want -1", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
}
```

Create `internal/agent/wtsinfoex_test.go`:
```go
package agent

import (
	"encoding/binary"
	"testing"
	"time"
)

func wtsBuffer(level uint32, lastInput, current int64) []byte {
	buf := make([]byte, 208)
	binary.LittleEndian.PutUint32(buf[0:4], level)
	binary.LittleEndian.PutUint64(buf[192:200], uint64(lastInput))
	binary.LittleEndian.PutUint64(buf[200:208], uint64(current))
	return buf
}

func TestParseWTSIdle(t *testing.T) {
	const base = int64(133000000000000000)
	// 30 s = 30e9 ns = 300_000_000 * 100 ns ticks.
	got, err := parseWTSIdle(wtsBuffer(1, base, base+300_000_000))
	if err != nil || got != 30*time.Second {
		t.Fatalf("got %v, %v; want 30s", got, err)
	}
	for name, buf := range map[string][]byte{
		"short":       make([]byte, 100),
		"bad level":   wtsBuffer(2, base, base+300_000_000),
		"no input":    wtsBuffer(1, 0, base),
		"future":      wtsBuffer(1, base, base-1),
	} {
		if _, err := parseWTSIdle(buf); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}
```

- [ ] **Step 3: Run tests to verify they fail**

Run: `go test ./internal/agent -run 'TestCollectIdleSeconds|TestParseWTSIdle' -v`
Expected: FAIL with undefined symbols (`collectIdleSeconds`, `getIdle`, `idleTimeout`, `parseWTSIdle`).

- [ ] **Step 4: Implement the collector**

`internal/agent/activity.go`:
```go
package agent

import (
	"context"
	"time"
)

var idleTimeout = 2 * time.Second

var getIdle = platformIdle

func collectIdleSeconds(ctx context.Context) float64 {
	ctx, cancel := context.WithTimeout(ctx, idleTimeout)
	defer cancel()
	d, err := getIdle(ctx)
	if err != nil || d < 0 {
		return -1
	}
	return d.Seconds()
}
```

`internal/agent/activity_unix.go` (`//go:build linux || darwin`):
```go
package agent

import (
	"context"
	"time"

	"github.com/lextoumbourou/idle"
)

func platformIdle(ctx context.Context) (time.Duration, error) {
	return idle.GetContext(ctx)
}
```

`internal/agent/activity_other.go` (`//go:build !linux && !darwin && !windows`):
```go
package agent

import (
	"context"
	"errors"
	"time"
)

func platformIdle(context.Context) (time.Duration, error) {
	return 0, errors.New("idle detection unsupported on this OS")
}
```

`internal/agent/wtsinfoex.go`:
```go
package agent

import (
	"encoding/binary"
	"errors"
	"time"
)

const (
	wtsSessionInfoEx        = 25
	wtsInfoExMinLen         = 208
	wtsInfoExLastInputOff   = 192
	wtsInfoExCurrentTimeOff = 200
)

func parseWTSIdle(buf []byte) (time.Duration, error) {
	if len(buf) < wtsInfoExMinLen {
		return 0, errors.New("WTSINFOEXW: buffer too short")
	}
	if level := binary.LittleEndian.Uint32(buf[0:4]); level != 1 {
		return 0, errors.New("WTSINFOEXW: unsupported level")
	}
	lastInput := int64(binary.LittleEndian.Uint64(buf[wtsInfoExLastInputOff : wtsInfoExLastInputOff+8]))
	current := int64(binary.LittleEndian.Uint64(buf[wtsInfoExCurrentTimeOff : wtsInfoExCurrentTimeOff+8]))
	if lastInput <= 0 || current < lastInput {
		return 0, errors.New("WTSINFOEXW: invalid input timestamps")
	}
	return time.Duration(current-lastInput) * 100 * time.Nanosecond, nil
}
```

`internal/agent/activity_windows.go` (`//go:build windows`):
- `platformIdle(ctx)` checks `ctx.Err()` first, calls `windows.WTSGetActiveConsoleSessionId()`; `0xFFFFFFFF` → error.
- Load `wtsapi32.dll` with `windows.NewLazySystemDLL("wtsapi32.dll")`; call `WTSQuerySessionInformationW(WTS_CURRENT_SERVER_HANDLE=0, sessionID, wtsSessionInfoEx, &buf, &size)`; on `ret == 0` return error; defer `WTSFreeMemory(buf)`; convert buffer with `unsafe.Slice((*byte)(unsafe.Pointer(buf)), int(size))` and return `parseWTSIdle`.
- Must compile with `GOOS=windows` and use no cgo.

- [ ] **Step 5: Run tests and cross-builds**

Run:
```bash
go test ./internal/agent -run 'TestCollectIdleSeconds|TestParseWTSIdle' -v
go build ./...
GOOS=linux GOARCH=arm GOARM=7 go build ./cmd/agent
GOOS=linux GOARCH=amd64 go build ./cmd/agent
GOOS=darwin GOARCH=arm64 go build ./cmd/agent
GOOS=darwin GOARCH=amd64 go build ./cmd/agent
GOOS=windows GOARCH=amd64 go build ./cmd/agent
GOOS=windows GOARCH=amd64 go test -c -o /tmp/agent_windows.test.exe ./internal/agent && rm -f /tmp/agent_windows.test.exe
```
Expected: all pass/compile with no output errors.

- [ ] **Step 6: Record the decision**

Amend `docs/adr/0010-activity-detection.md`: status `Accepted`, updated date, decision now documents: idle-time only for now (foreground process still deferred), `github.com/lextoumbourou/idle` on Linux/macOS, Windows WTS active-console query (because of session-0 service), 5-minute threshold, unknown semantics, no server-side history.
Amend `AGENTS.md` dependency budget bullet to allow `github.com/lextoumbourou/idle` (and its transitive `purego`/`godbus`/`xgb`) for the agent, referencing ADR-0010.

- [ ] **Step 7: Commit**

```bash
git add go.mod go.sum internal/agent/activity.go internal/agent/activity_unix.go internal/agent/activity_windows.go internal/agent/activity_other.go internal/agent/wtsinfoex.go internal/agent/activity_test.go internal/agent/wtsinfoex_test.go docs/adr/0010-activity-detection.md AGENTS.md
git commit -m "feat(agent): collect idle time with OS-specific providers"
```

---

### Task 2: Wire idle time into metrics and verify server gauge

**Files:**
- Modify: `internal/agent/collect.go`
- Modify: `internal/agent/agent.go`
- Test: `internal/agent/activity_test.go` (extend or add `collect_idle_test.go`)
- Test: `internal/server/server_test.go`

**Interfaces:**
- Consumes: `collectIdleSeconds(ctx) float64`, `getIdle`, `idleTimeout` from Task 1.
- Produces: `collectMetrics(ctx context.Context) protocol.Metrics`, `collectMetricsBlocking(ctx context.Context) protocol.Metrics`, `buildMetrics(ctx context.Context, percent []float64) protocol.Metrics`.

- [ ] **Step 1: Write the failing tests**

Add to `internal/agent/collect_idle_test.go`:
```go
package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBuildMetricsIncludesIdleSeconds(t *testing.T) {
	oldGet := getIdle
	t.Cleanup(func() { getIdle = oldGet })

	getIdle = func(context.Context) (time.Duration, error) { return 42 * time.Second, nil }
	m := buildMetrics(context.Background(), []float64{12.5})
	if m.CPU != 12.5 || m.IdleSeconds != 42 {
		t.Fatalf("metrics = %+v", m)
	}

	getIdle = func(context.Context) (time.Duration, error) { return 0, errors.New("unsupported") }
	m = buildMetrics(context.Background(), []float64{1})
	if m.IdleSeconds != -1 {
		t.Fatalf("unknown idle = %v, want -1", m.IdleSeconds)
	}
}
```

Add to `internal/server/server_test.go`:
```go
func TestMetricsHandlerIdleSecondsKnownAndUnknown(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	known, _, _ := store.AddMachine("known")
	unknown, _, _ := store.AddMachine("unknown")
	srv := New(store)
	srv.Hub.UpdateMetrics(known.ID, protocol.Metrics{IdleSeconds: 42})
	srv.Hub.UpdateMetrics(unknown.ID, protocol.Metrics{IdleSeconds: -1})

	rec := httptest.NewRecorder()
	srv.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `roost_idle_seconds{machine="`+known.ID+`"`) || !strings.Contains(body, " 42\n") {
		t.Fatalf("known idle metric missing:\n%s", body)
	}
	if strings.Contains(body, `roost_idle_seconds{machine="`+unknown.ID+`"`) {
		t.Fatalf("unknown idle metric must be omitted:\n%s", body)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/agent ./internal/server -run 'TestBuildMetricsIncludesIdleSeconds|TestMetricsHandlerIdleSecondsKnownAndUnknown' -v`
Expected: FAIL (signature mismatch / missing idle wiring and server test may already pass if gauge exists; if server test passes, keep it as regression proof).

- [ ] **Step 3: Wire collection into metrics**

Change `internal/agent/collect.go`:
- `buildMetrics(ctx context.Context, percent []float64)` sets `IdleSeconds: collectIdleSeconds(ctx)` in the initial `protocol.Metrics` literal instead of `-1`.
- `collectMetrics(ctx context.Context)` and `collectMetricsBlocking(ctx context.Context)` accept and forward `ctx`.
Change `internal/agent/agent.go`:
- line ~127: `collectMetricsBlocking(ctx)`
- line ~196: `collectMetrics(ctx)`

- [ ] **Step 4: Run tests**

Run: `go test ./internal/agent ./internal/server -v`
Expected: PASS (all existing tests plus new ones).

- [ ] **Step 5: Commit**

```bash
git add internal/agent/collect.go internal/agent/agent.go internal/agent/collect_idle_test.go internal/server/server_test.go
git commit -m "feat(agent): report idle seconds in metrics"
```

---

### Task 3: Dashboard activity state

**Files:**
- Modify: `web/static/app.js`
- Modify: `web/static/styles.css`

**Interfaces:**
- Consumes: `machine.metrics.idle_seconds` from API (`protocol.Metrics.IdleSeconds`).
- Produces: helpers `activityOf(m) -> {state, detail}` and `activityBadge(m)`; constant `ACTIVITY_IDLE_SECONDS = 300`.

- [ ] **Step 1: Add helpers and render activity**

In `web/static/app.js`:
- Add near `badge(online)`:
```js
const ACTIVITY_IDLE_SECONDS = 300;
function activityOf(m) {
  const idle = m && m.online && m.metrics ? m.metrics.idle_seconds : null;
  if (idle == null || idle < 0) return { state: "unknown", detail: "no activity data" };
  return {
    state: idle < ACTIVITY_IDLE_SECONDS ? "active" : "inactive",
    detail: `idle ${fmtUptime(idle)}`,
  };
}
function activityBadge(m) {
  const a = activityOf(m);
  return h("span", { class: `badge activity ${a.state}`, title: a.detail }, a.state);
}
```
- `machineTable`: add `<span>Activity</span>` as the 10th header cell and `h("span", {}, activityBadge(m))` as the 10th cell of each row (after Last seen).
- `detail`: add an Activity card after Status:
```js
card("Activity", activityBadge(m), h("p", { class: "muted" }, activityOf(m).detail)),
```
- Ensure offline machines and machines with missing metrics show `unknown` (covered by `activityOf`).

In `web/static/styles.css`:
- Add `80px` as the last track of `.row` `grid-template-columns` (10 columns total).
- Add `.badge.activity.active { color: var(--accent); border-color: var(--accent); }`, `.badge.activity.inactive { color: #d29922; border-color: #d29922; }`, and keep `.badge.activity.unknown` muted.
- In the two responsive `.row > :nth-child(...)` hide rules, also hide `:nth-child(10)` so mobile layout keeps its existing column counts.

- [ ] **Step 2: Syntax check and visual verification**

Run:
```bash
node --check web/static/app.js
```
Expected: no output, exit 0.

Then with the local server + agent running (see `AGENTS.md` visual check instructions), run `make visual` and inspect `.visual/02-list.png` and `.visual/03-detail.png`:
- An online machine with idle data shows the Activity column/card as `active` or `inactive` with `idle <duration>`.
- A machine with no agent metrics or an offline machine shows `unknown` / `no activity data`.

- [ ] **Step 3: Commit**

```bash
git add web/static/app.js web/static/styles.css
git commit -m "feat(dashboard): show user activity state"
```

---

### Task 4: Grafana activity panels and metrics docs

**Files:**
- Modify: `deploy/grafana/roost-dashboard-configmap.yaml`
- Modify: `deploy/otel/README.md`

**Interfaces:**
- Consumes: `roost_idle_seconds` emitted by server when `IdleSeconds >= 0` (Task 2).
- Produces: two Grafana panels (user active state and active-time percentage over selected range).

- [ ] **Step 1: Add panels to the dashboard JSON**

Add to `panels` in `deploy/grafana/roost-dashboard-configmap.yaml`:
- Panel id 8, type `timeseries`, title `User active`, gridPos `{"x": 0, "y": 24, "w": 12, "h": 8}`, datasource `{"type": "prometheus", "uid": "$datasource"}`, target `{"refId": "A", "expr": "roost_idle_seconds < bool 300", "legendFormat": "{{name}}"}`, description `1 = active (idle < 5 min), 0 = inactive; missing = unknown`.
- Panel id 9, type `stat`, title `Active time %`, gridPos `{"x": 12, "y": 24, "w": 12, "h": 8}`, datasource same, target `{"refId": "A", "expr": "100 * avg_over_time((roost_idle_seconds < bool 300)[$__range:1m])", "instant": true, "legendFormat": "{{name}}"}`, description `Percentage of known samples active (idle < 5 min) over the selected time range (1–7 days); unknown periods are gaps.`, reduceOptions `calcs: ["lastNotNull"]`, fieldConfig unit `percent`, min 0, max 100.

Update `deploy/otel/README.md` series section with a short note: `roost_idle_seconds` is emitted only when known (`-1` = unknown is omitted), 5-minute threshold, and the dashboard's activity panels use a `< bool 300` query.

- [ ] **Step 2: Validate JSON and query text**

Run:
```bash
python3 - <<'PY'
import json
from pathlib import Path
text = Path("deploy/grafana/roost-dashboard-configmap.yaml").read_text()
block = text.split("roost-dashboard.json: |-\n", 1)[1]
json.loads("\n".join(line[4:] for line in block.splitlines()))
print("valid dashboard json")
PY
```
Expected: `valid dashboard json`.
If a live Prometheus/Grafana is available, apply and verify both panel queries over a 1–7 day range; otherwise note this as a manual deployment check.

- [ ] **Step 3: Commit**

```bash
git add deploy/grafana/roost-dashboard-configmap.yaml deploy/otel/README.md
git commit -m "feat(grafana): add user activity panels"
```

---

### Task 5: Update roadmap/spec/agent docs and full verification

**Files:**
- Modify: `ROADMAP.md`
- Modify: `SPECS.md`
- Modify: `AGENTS.md` (architecture/current status lines)
- Modify: `docs/adr/0010-activity-detection.md` if any status details remain

**Interfaces:**
- Consumes: all prior tasks.
- Produces: documentation consistent with shipped behavior.

- [ ] **Step 1: Update backlog and docs**

- `ROADMAP.md`: replace the deferred `Activity detection (idle/foreground)` item with a checked idle-time item (`- [x] User idle time detection: active/inactive/unknown in dashboard, 5 min threshold, Windows WTS + idle module, Grafana panels; ADR-0010`) and a separate deferred foreground item (`- [-] Foreground process detection pending analysis (ADR-0010)`).
- `SPECS.md`: update the activity lines from "adiada no v1" (idle/foreground together) to record idle time implemented as best-effort (foreground still deferred, per ADR-0010); keep the distinction online vs user active and unknown semantics.
- `AGENTS.md`: add the Activity dashboard behavior to the dashboard bullet and note idle-time metrics in `Current status` (do not repeat the dependency bullet text changed in Task 1).

- [ ] **Step 2: Full gate**

Run:
```bash
make check
```
Expected: gofmt/go fix no changes, all tests pass, golangci-lint 0 issues, govulncheck no vulnerabilities.

- [ ] **Step 3: Commit**

```bash
git add ROADMAP.md SPECS.md AGENTS.md docs/adr/0010-activity-detection.md
git commit -m "docs: record idle time detection"
```
