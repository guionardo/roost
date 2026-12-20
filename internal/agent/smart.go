package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

const smartOutputLimit = 1 << 20

var smartCommandTimeout = 5 * time.Second

var errSmartOutputLimit = errors.New("smartctl output exceeded limit")

func ParseSmartInterval(value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("smart interval must not be negative: %s", value)
	}
	return d, nil
}

type smartRunner func(ctx context.Context, name string, args ...string) (stdout, stderr []byte, exitCode int, err error)

type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func newCappedBuffer(limit int) *cappedBuffer {
	return &cappedBuffer{limit: limit}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		b.overflow = true
		return 0, errSmartOutputLimit
	}
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		if len(p) == 0 {
			return 0, nil
		}
		b.overflow = true
		return 0, errSmartOutputLimit
	}
	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.overflow = true
		return remaining, errSmartOutputLimit
	}
	return b.buf.Write(p)
}

func (b *cappedBuffer) Bytes() []byte { return b.buf.Bytes() }

func (b *cappedBuffer) Len() int { return b.buf.Len() }

func (b *cappedBuffer) Overflow() bool { return b.overflow }

func smartExecRunner(ctx context.Context, name string, args ...string) (stdout, stderr []byte, exitCode int, err error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	outBuf := newCappedBuffer(smartOutputLimit)
	errBuf := newCappedBuffer(smartOutputLimit)
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf
	runErr := cmd.Run()
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	if outBuf.Overflow() || errBuf.Overflow() {
		return outBuf.Bytes(), errBuf.Bytes(), exitCode, errSmartOutputLimit
	}
	if ctx.Err() != nil {
		return outBuf.Bytes(), errBuf.Bytes(), exitCode, ctx.Err()
	}
	if runErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
			return outBuf.Bytes(), errBuf.Bytes(), exitErr.ExitCode(), nil
		}
		return outBuf.Bytes(), errBuf.Bytes(), exitCode, runErr
	}
	return outBuf.Bytes(), errBuf.Bytes(), exitCode, nil
}

type smartCollector struct {
	path     string
	interval time.Duration
	goos     string
	run      smartRunner
	lookPath func(string) (string, error)
	status   *statusWriter
	now      func() time.Time

	mu      sync.RWMutex
	current *protocol.SmartReport
}

func newSmartCollector(path string, interval time.Duration, status *statusWriter) *smartCollector {
	return &smartCollector{
		path:     path,
		interval: interval,
		goos:     runtime.GOOS,
		run:      smartExecRunner,
		lookPath: exec.LookPath,
		status:   status,
		now:      time.Now,
	}
}

func (c *smartCollector) Run(ctx context.Context) {
	if c == nil || c.interval <= 0 {
		return
	}
	c.Poll(ctx)
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.Poll(ctx)
		}
	}
}

func (c *smartCollector) Snapshot() *protocol.SmartReport {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.current == nil {
		return nil
	}
	cloned := cloneSmartReport(*c.current)
	return &cloned
}

func cloneSmartReport(r protocol.SmartReport) protocol.SmartReport {
	out := r
	if r.Drives != nil {
		out.Drives = make([]protocol.SmartDrive, len(r.Drives))
		for i, d := range r.Drives {
			if d.TemperatureC != nil {
				v := *d.TemperatureC
				d.TemperatureC = &v
			}
			if d.WearPercent != nil {
				v := *d.WearPercent
				d.WearPercent = &v
			}
			if d.ReallocatedSectors != nil {
				v := *d.ReallocatedSectors
				d.ReallocatedSectors = &v
			}
			out.Drives[i] = d
		}
	}
	return out
}

func (c *smartCollector) runCommand(ctx context.Context, tool string, args ...string) ([]byte, []byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, smartCommandTimeout)
	defer cancel()
	return c.run(ctx, tool, args...)
}

func (c *smartCollector) Poll(ctx context.Context) protocol.SmartReport {
	now := c.now()
	toolName := c.path
	if toolName == "" {
		toolName = "smartctl"
	}
	tool, err := c.lookPath(toolName)
	if err != nil {
		return c.finish(protocol.SmartReport{
			State:     "missing_tool",
			Message:   fmt.Sprintf("smartctl not found (%s)", toolName),
			Remedy:    smartMissingToolRemedy(c.goos),
			CheckedAt: now.Unix(),
		})
	}

	stdout, stderr, exitCode, runErr := c.runCommand(ctx, tool, "--scan", "-j")
	combined := combineSmartOutput(stdout, stderr)
	permission := isSmartPermissionError(combined)
	devices, parseErr := parseSmartScan(stdout)
	if permission || runErr != nil || parseErr != nil {
		state, remedy := "error", smartDriveErrorRemedy
		if permission {
			state, remedy = "permission_denied", smartPermissionRemedy(c.goos)
		}
		detail := smartErrorText(stdout, stderr, runErr, parseErr, exitCode)
		return c.finish(protocol.SmartReport{
			State:     state,
			Message:   "smartctl --scan failed: " + detail,
			Remedy:    remedy,
			CheckedAt: now.Unix(),
		})
	}

	seen := make(map[string]struct{}, len(devices))
	unique := make([]smartDevice, 0, len(devices))
	for _, d := range devices {
		if _, ok := seen[d.Name]; ok {
			continue
		}
		seen[d.Name] = struct{}{}
		unique = append(unique, d)
	}
	if len(unique) == 0 {
		return c.finish(protocol.SmartReport{
			State:     "ok",
			Message:   "no SMART devices found",
			CheckedAt: now.Unix(),
		})
	}

	drives := make([]protocol.SmartDrive, 0, len(unique))
	failed, permissionFailed := 0, 0
	for _, d := range unique {
		drive, permission := c.pollDrive(ctx, tool, d)
		drives = append(drives, drive)
		if drive.Error != "" {
			failed++
			if permission {
				permissionFailed++
			}
		}
	}

	report := protocol.SmartReport{CheckedAt: now.Unix(), Drives: drives}
	switch {
	case failed == 0:
		report.State = "ok"
	case failed < len(drives):
		report.State = "ok"
		report.Message = fmt.Sprintf("%d of %d drives reported errors", failed, len(drives))
		report.Remedy = smartDriveErrorRemedy
		if permissionFailed > 0 {
			report.Remedy = smartPermissionRemedy(c.goos)
		}
	case permissionFailed == len(drives):
		report.State = "permission_denied"
		report.Message = fmt.Sprintf("smartctl could not access %d drives: permission denied", len(drives))
		report.Remedy = smartPermissionRemedy(c.goos)
	default:
		report.State = "error"
		report.Message = fmt.Sprintf("smartctl failed for all %d drives", len(drives))
		report.Remedy = smartDriveErrorRemedy
		if permissionFailed > 0 {
			report.Remedy = smartPermissionRemedy(c.goos)
		}
	}
	return c.finish(report)
}

type smartAttempt struct {
	stdout     []byte
	stderr     []byte
	exitCode   int
	err        error
	parseErr   error
	drive      protocol.SmartDrive
	permission bool
}

func (a smartAttempt) ok() bool { return a.err == nil && a.parseErr == nil }

func (c *smartCollector) queryDrive(ctx context.Context, tool string, args []string) smartAttempt {
	stdout, stderr, exitCode, err := c.runCommand(ctx, tool, args...)
	attempt := smartAttempt{
		stdout:     stdout,
		stderr:     stderr,
		exitCode:   exitCode,
		err:        err,
		permission: isSmartPermissionError(combineSmartOutput(stdout, stderr)),
	}
	if err == nil {
		attempt.drive, attempt.parseErr = parseSmartDrive("", stdout, exitCode)
	}
	return attempt
}

func (c *smartCollector) failedDrive(device string, attempt smartAttempt) (protocol.SmartDrive, bool) {
	drive := protocol.SmartDrive{
		Device: device,
		Health: "unknown",
		Error:  smartErrorText(attempt.stdout, attempt.stderr, attempt.err, attempt.parseErr, attempt.exitCode),
	}
	if attempt.permission {
		drive.Remedy = smartPermissionRemedy(c.goos)
	} else {
		drive.Remedy = smartDriveErrorRemedy
	}
	return drive, attempt.permission
}

func (c *smartCollector) pollDrive(ctx context.Context, tool string, d smartDevice) (protocol.SmartDrive, bool) {
	args := []string{"-j", "-a"}
	if d.Type != "" {
		args = append(args, "-d", d.Type)
	}
	args = append(args, d.Name)
	attempt := c.queryDrive(ctx, tool, args)
	if attempt.permission {
		return c.failedDrive(d.Name, attempt)
	}
	if attempt.ok() {
		attempt.drive.Device = d.Name
		return attempt.drive, false
	}
	if d.Type != "" && attempt.err == nil {
		retry := c.queryDrive(ctx, tool, []string{"-j", "-a", d.Name})
		if retry.permission {
			return c.failedDrive(d.Name, retry)
		}
		if retry.ok() {
			retry.drive.Device = d.Name
			return retry.drive, false
		}
		attempt = retry
	}
	return c.failedDrive(d.Name, attempt)
}

func (c *smartCollector) finish(report protocol.SmartReport) protocol.SmartReport {
	c.mu.Lock()
	prev := c.current
	stored := cloneSmartReport(report)
	c.current = &stored
	c.mu.Unlock()
	c.status.SetSmart(report)
	c.logTransitions(prev, report)
	return report
}

func (c *smartCollector) logTransitions(prev *protocol.SmartReport, next protocol.SmartReport) {
	if prev == nil || prev.State != next.State {
		if next.State == "ok" {
			slog.Info("smart status", "state", next.State, "drives", len(next.Drives), "message", next.Message)
		} else {
			slog.Warn("smart status", "state", next.State, "message", next.Message, "remedy", next.Remedy)
		}
	}
	prevDrives := make(map[string]protocol.SmartDrive)
	if prev != nil {
		for _, d := range prev.Drives {
			prevDrives[d.Device] = d
		}
	}
	for _, d := range next.Drives {
		alert := d.Health == "failed" || d.Error != ""
		if !alert {
			continue
		}
		if p, ok := prevDrives[d.Device]; ok && (p.Health == "failed" || p.Error != "") {
			continue
		}
		slog.Warn("smart drive", "device", d.Device, "health", d.Health, "error", d.Error, "remedy", d.Remedy)
	}
}

func combineSmartOutput(stdout, stderr []byte) []byte {
	out := make([]byte, 0, len(stdout)+len(stderr)+1)
	out = append(out, stdout...)
	out = append(out, '\n')
	return append(out, stderr...)
}

func smartErrorText(stdout, stderr []byte, runErr, parseErr error, exitCode int) string {
	detail := firstNonEmptyLine(string(stderr))
	msg := smartctlErrorMessage(stdout)
	switch {
	case detail != "":
	case msg != "":
		detail = msg
	case runErr != nil:
		detail = runErr.Error()
	case parseErr != nil:
		detail = parseErr.Error()
	case exitCode != 0:
		detail = fmt.Sprintf("exit status %d", exitCode)
	default:
		detail = "unknown error"
	}
	if exitCode > 0 && !strings.Contains(detail, fmt.Sprintf("exit %d", exitCode)) {
		detail += fmt.Sprintf(" (exit %d)", exitCode)
	}
	if len(detail) > 512 {
		detail = detail[:512]
	}
	return detail
}

func firstNonEmptyLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
