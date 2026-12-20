//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func init() {
	// xgb logs connection chatter (e.g. a missing Xauthority) straight to stderr.
	xgb.Logger = log.New(io.Discard, "", 0)
}

// platformForeground reads the active X11 window PID via EWMH and resolves its
// process name. Wayland-native and headless sessions return an error/empty.
func platformForeground(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(os.Getenv("DISPLAY")) == "" {
		return "", errors.New("DISPLAY is not set")
	}
	return x11ForegroundName(ctx)
}

func x11ForegroundName(ctx context.Context) (string, error) {
	conn, err := connectForegroundX11(ctx)
	if err != nil {
		return "", err
	}
	type result struct {
		name string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		name, err := queryX11Foreground(conn)
		done <- result{name: name, err: err}
	}()
	select {
	case res := <-done:
		conn.Close()
		if res.err != nil {
			return "", res.err
		}
		return res.name, nil
	case <-ctx.Done():
		conn.Close()
		return "", ctx.Err()
	}
}

func connectForegroundX11(ctx context.Context) (*xgb.Conn, error) {
	type result struct {
		conn *xgb.Conn
		err  error
	}
	ready := make(chan result)
	go func() {
		conn, err := xgb.NewConn()
		select {
		case ready <- result{conn: conn, err: err}:
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
		}
	}()
	select {
	case res := <-ready:
		return res.conn, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func queryX11Foreground(conn *xgb.Conn) (string, error) {
	setup := xproto.Setup(conn)
	if len(setup.Roots) == 0 {
		return "", errors.New("X11 setup has no screens")
	}
	root := setup.DefaultScreen(conn).Root
	activeAtom, err := internForegroundAtom(conn, "_NET_ACTIVE_WINDOW")
	if err != nil {
		return "", err
	}
	pidAtom, err := internForegroundAtom(conn, "_NET_WM_PID")
	if err != nil {
		return "", err
	}
	activeReply, err := xproto.GetProperty(conn, false, xproto.Window(root), activeAtom, xproto.AtomWindow, 0, 1).Reply()
	if err != nil {
		return "", fmt.Errorf("read _NET_ACTIVE_WINDOW: %w", err)
	}
	active, err := foregroundCardinal(activeReply)
	if err != nil {
		return "", fmt.Errorf("_NET_ACTIVE_WINDOW: %w", err)
	}
	if active == 0 || xproto.Window(active) == root {
		return "", errors.New("no active window")
	}
	pidReply, err := xproto.GetProperty(conn, false, xproto.Window(active), pidAtom, xproto.AtomCardinal, 0, 1).Reply()
	if err != nil {
		return "", fmt.Errorf("read _NET_WM_PID: %w", err)
	}
	pid, err := foregroundCardinal(pidReply)
	if err != nil {
		return "", fmt.Errorf("_NET_WM_PID: %w", err)
	}
	if pid == 0 || pid > 1<<31-1 {
		return "", errors.New("invalid foreground window PID")
	}
	return processNameForPID(int(pid))
}

func internForegroundAtom(conn *xgb.Conn, name string) (xproto.Atom, error) {
	reply, err := xproto.InternAtom(conn, false, uint16(len(name)), name).Reply()
	if err != nil {
		return 0, fmt.Errorf("intern %s: %w", name, err)
	}
	if reply == nil || reply.Atom == 0 {
		return 0, fmt.Errorf("intern %s: empty atom", name)
	}
	return reply.Atom, nil
}

func foregroundCardinal(reply *xproto.GetPropertyReply) (uint32, error) {
	if reply == nil || reply.Format != 32 || len(reply.Value) < 4 {
		return 0, errors.New("property missing or not 32-bit")
	}
	return xgb.Get32(reply.Value[:4]), nil
}

func processNameForPID(pid int) (string, error) {
	if pid <= 0 {
		return "", errors.New("invalid pid")
	}
	dir := "/proc/" + strconv.Itoa(pid)
	if data, err := os.ReadFile(dir + "/comm"); err == nil {
		if name := strings.TrimSpace(string(data)); name != "" {
			return name, nil
		}
	}
	if target, err := os.Readlink(dir + "/exe"); err == nil {
		if name := filepath.Base(target); name != "" && name != "." && name != "/" {
			return strings.TrimSuffix(name, " (deleted)"), nil
		}
	}
	return "", fmt.Errorf("process %d name unavailable", pid)
}
