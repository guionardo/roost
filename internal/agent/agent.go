package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/go/mid"
	"github.com/guionardo/roost/internal/protocol"
)

type Config struct {
	ServerURL string
	Token     string
	Heartbeat time.Duration
	Metrics   time.Duration
	Version   string
}

type Agent struct {
	cfg      Config
	hardware string
	dialer   websocket.Dialer
}

func New(cfg Config) *Agent {
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 10 * time.Second
	}
	if cfg.Metrics <= 0 {
		cfg.Metrics = 30 * time.Second
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}
	return &Agent{
		cfg:      cfg,
		hardware: hardwareID(),
		dialer:   websocket.Dialer{HandshakeTimeout: 10 * time.Second},
	}
}

// hardwareID is the hashed, stable machine fingerprint from mid. mid can expose
// serial numbers, so only the hash leaves the host.
func hardwareID() string {
	id := mid.MachineID()
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// Run reconnects forever with exponential backoff until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) {
	backoff := time.Second
	for {
		connected, err := a.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff = time.Second
		}
		if err != nil {
			slog.Warn("disconnected", "err", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (a *Agent) session(ctx context.Context) (connected bool, err error) {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+a.cfg.Token)
	conn, resp, err := a.dialer.DialContext(ctx, a.cfg.ServerURL, header)
	if err != nil {
		if resp != nil {
			return false, fmt.Errorf("dial: %w (status %s)", err, resp.Status)
		}
		return false, fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()

	reg := a.register()
	if err := writeJSON(conn, protocol.TypeRegister, reg); err != nil {
		return true, err
	}
	slog.Info("connected", "hostname", reg.Hostname, "os", reg.OS, "arch", reg.Arch)
	if err := writeJSON(conn, protocol.TypeMetrics, collectMetricsBlocking()); err != nil {
		return true, err
	}

	heartbeat := time.NewTicker(a.cfg.Heartbeat)
	defer heartbeat.Stop()
	metrics := time.NewTicker(a.cfg.Metrics)
	defer metrics.Stop()

	readErr := make(chan error, 1)
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				readErr <- err
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case err := <-readErr:
			return true, err
		case <-heartbeat.C:
			if err := writeJSON(conn, protocol.TypeHeartbeat, struct{}{}); err != nil {
				return true, err
			}
		case <-metrics.C:
			if err := writeJSON(conn, protocol.TypeMetrics, collectMetrics()); err != nil {
				return true, err
			}
		}
	}
}

func (a *Agent) register() protocol.Register {
	host, _ := os.Hostname()
	return protocol.Register{
		Hostname:   host,
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Version:    a.cfg.Version,
		HardwareID: a.hardware,
	}
}

func writeJSON(conn *websocket.Conn, typ string, v any) error {
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return conn.WriteMessage(websocket.TextMessage, protocol.Marshal(typ, "", v))
}
