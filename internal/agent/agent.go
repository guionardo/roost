package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/go/mid"
	"github.com/guionardo/roost/internal/protocol"
)

type Config struct {
	ServerURL         string
	Token             string
	Heartbeat         time.Duration
	Metrics           time.Duration
	Version           string
	DisableUpdate     bool
	UpdateChannel     string
	LogFile           string
	LogMaxSize        int64
	LogBackups        int
	StatusFile        string
	IdleDir           string
	SmartctlPath      string
	SmartInterval     time.Duration
	TransferRoots     []string
	TransferMaxBytes  int64
	TransferRootsFile string
	ServerURLFile     string
}

type Agent struct {
	cfg           Config
	hardware      string
	dialer        websocket.Dialer
	updateTrigger chan string
	statusMu      sync.Mutex
	statusWrite   func(typ, id string, v any) error
	status        *statusWriter
	smart         *smartCollector
	serverMu      sync.RWMutex
	serverURL     string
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
	setIdleStateDir(cfg.IdleDir)
	if cfg.ServerURLFile == "" {
		cfg.ServerURLFile = DefaultServerURLFile(cfg.LogFile)
	}
	if persisted, err := LoadServerURLFile(cfg.ServerURLFile); err != nil {
		slog.Warn("ignoring persisted server URL", "path", cfg.ServerURLFile, "err", err)
	} else if persisted != "" {
		cfg.ServerURL = persisted
	}
	a := &Agent{
		cfg:           cfg,
		hardware:      hardwareID(),
		dialer:        websocket.Dialer{HandshakeTimeout: 10 * time.Second},
		updateTrigger: make(chan string, 1),
		status:        newStatusWriter(cfg.StatusFile, cfg),
		serverURL:     cfg.ServerURL,
	}
	if cfg.SmartInterval > 0 {
		a.smart = newSmartCollector(cfg.SmartctlPath, cfg.SmartInterval, a.status)
	} else {
		a.status.SetSmart(protocol.SmartReport{State: "disabled"})
	}
	return a
}

func (a *Agent) attachSmart(m protocol.Metrics) protocol.Metrics {
	m.Smart = a.smart.Snapshot()
	return m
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
	if a.smart != nil {
		go a.smart.Run(ctx)
	}
	if !a.cfg.DisableUpdate {
		go a.updateLoop(ctx)
	}
	backoff := time.Second
	for {
		connected, err := a.session(ctx)
		if errors.Is(err, errAgentServerURLChanged) {
			a.status.SetDisconnected(nil)
			backoff = time.Second
			continue
		}
		if ctx.Err() != nil {
			a.status.SetStopped()
			return
		}
		a.status.SetDisconnected(err)
		if connected {
			backoff = time.Second
		}
		if err != nil {
			slog.Warn("disconnected", "err", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			a.status.SetStopped()
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (a *Agent) session(ctx context.Context) (connected bool, err error) {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+a.cfg.Token)
	conn, resp, err := a.dialer.DialContext(ctx, a.currentServerURL(), header)
	if err != nil {
		if resp != nil {
			return false, fmt.Errorf("dial: %w (status %s)", err, resp.Status)
		}
		return false, fmt.Errorf("dial: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var writeMu sync.Mutex
	write := func(typ, id string, v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteMessage(websocket.TextMessage, protocol.Marshal(typ, id, v))
	}
	a.setStatusWriter(write)
	defer a.setStatusWriter(nil)
	terms := newTermManager(write)
	defer terms.CloseAll()
	files := newFileManager(a.cfg.TransferRoots, a.cfg.TransferMaxBytes, write)
	files.rootsPath = a.cfg.TransferRootsFile
	if files.rootsPath == "" {
		files.rootsPath = DefaultTransferRootsPath(a.cfg.LogFile)
	}
	defer files.CloseAll()

	reg := a.register()
	if err := write(protocol.TypeRegister, "", reg); err != nil {
		return true, err
	}
	slog.Info("connected", "hostname", reg.Hostname, "os", reg.OS, "arch", reg.Arch)
	payload := a.attachSmart(collectMetricsBlocking(ctx))
	a.status.SetMetrics(payload, lastIdleError())
	if err := write(protocol.TypeMetrics, "", payload); err != nil {
		return true, err
	}
	a.status.SetConnected()
	if !a.cfg.DisableUpdate {
		a.triggerUpdateCheck("")
	}

	heartbeat := time.NewTicker(a.cfg.Heartbeat)
	defer heartbeat.Stop()
	metrics := time.NewTicker(a.cfg.Metrics)
	defer metrics.Stop()

	readErrCh := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				readErrCh <- err
				return
			}
			env, err := protocol.Decode(data)
			if err != nil {
				continue
			}
			switch env.Type {
			case protocol.TypeCheckUpdate:
				slog.Info("server command", "command", env.Type, "request_id", env.ID)
				a.triggerUpdateCheck(env.ID)
			case protocol.TypeGetProcs:
				slog.Info("server command", "command", env.Type, "request_id", env.ID)
				var req protocol.ProcessRequest
				_ = protocol.Into(env, &req)
				_ = write(protocol.TypeProcesses, env.ID, collectProcesses(req))
			case protocol.TypeGetLogs:
				slog.Info("server command", "command", env.Type, "request_id", env.ID)
				var req protocol.LogRequest
				_ = protocol.Into(env, &req)
				_ = write(protocol.TypeLogs, env.ID, a.logTail(req.MaxBytes))
			case protocol.TypeTermOpen:
				var req protocol.TermOpen
				if protocol.Into(env, &req) == nil {
					slog.Info("terminal open", "session_id", env.ID, "cols", req.Cols, "rows", req.Rows)
					terms.Open(env.ID, req.Cols, req.Rows)
				}
			case protocol.TypeTermData:
				var td protocol.TermData
				if protocol.Into(env, &td) == nil {
					terms.Write(env.ID, td.Data)
				}
			case protocol.TypeTermResize:
				var tr protocol.TermResize
				if protocol.Into(env, &tr) == nil {
					terms.Resize(env.ID, tr.Cols, tr.Rows)
				}
			case protocol.TypeTermClose:
				slog.Info("terminal close", "session_id", env.ID)
				terms.Close(env.ID)
			case protocol.TypeFileList:
				go files.HandleList(env)
			case protocol.TypeFileStat:
				go files.HandleStat(env)
			case protocol.TypeFileDownloadStart:
				files.StartDownload(env)
			case protocol.TypeFileUploadStart:
				files.StartUpload(env)
			case protocol.TypeFileUploadChunk, protocol.TypeFileUploadDone, protocol.TypeFileCommit, protocol.TypeFileAck, protocol.TypeFileCancel:
				files.Dispatch(env)
			case protocol.TypeFileRootsGet, protocol.TypeFileRootsSet:
				go files.HandleRoots(env)
			case protocol.TypeSetServerURL:
				var req protocol.SetServerURLRequest
				if protocol.Into(env, &req) == nil {
					res := a.applyServerURL(req.URL)
					_ = write(protocol.TypeServerURLResult, env.ID, res)
					if res.Error == "" {
						readErrCh <- errAgentServerURLChanged
						return
					}
				}
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case err := <-readErrCh:
			return true, err
		case <-heartbeat.C:
			if err := write(protocol.TypeHeartbeat, "", struct{}{}); err != nil {
				return true, err
			}
		case <-metrics.C:
			payload := a.attachSmart(collectMetrics(ctx))
			a.status.SetMetrics(payload, lastIdleError())
			if err := write(protocol.TypeMetrics, "", payload); err != nil {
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
		ServerURL:  a.currentServerURL(),
	}
}
