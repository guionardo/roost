package main

import (
	"cmp"
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/guionardo/roost/internal/agent"
)

var version = "dev"

func main() {
	server := flag.String("server", cmp.Or(os.Getenv("ROOST_SERVER"), "http://127.0.0.1:8080"), "server base URL or agent WebSocket URL")
	token := flag.String("token", os.Getenv("ROOST_TOKEN"), "machine token (or ROOST_TOKEN)")
	heartbeat := flag.Duration("heartbeat", 10*time.Second, "heartbeat interval")
	metrics := flag.Duration("metrics", 30*time.Second, "metrics interval")
	noUpdate := flag.Bool("no-update", false, "disable agent self-update")
	updateChannel := flag.String("update-channel", cmp.Or(os.Getenv("ROOST_UPDATE_CHANNEL"), "stable"), "update channel: stable or beta")
	logFile := flag.String("log-file", os.Getenv("ROOST_LOG_FILE"), "agent log file (default is per-OS)")
	logMaxSize := flag.Int64("log-max-size", 2<<20, "maximum log file size in bytes")
	logBackups := flag.Int("log-backups", 3, "number of rotated log files to keep")
	flag.Parse()

	if *token == "" {
		slog.Error("missing -token or ROOST_TOKEN")
		os.Exit(2)
	}
	endpoint, err := agent.ResolveURL(*server)
	if err != nil {
		slog.Error("invalid server URL", "err", err)
		os.Exit(2)
	}
	channel := strings.ToLower(strings.TrimSpace(*updateChannel))
	if channel != "stable" && channel != "beta" {
		slog.Error("invalid update channel", "channel", *updateChannel)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := agent.Config{
		ServerURL:     endpoint,
		Token:         *token,
		Heartbeat:     *heartbeat,
		Metrics:       *metrics,
		Version:       version,
		DisableUpdate: *noUpdate,
		UpdateChannel: channel,
		LogFile:       *logFile,
		LogMaxSize:    *logMaxSize,
		LogBackups:    *logBackups,
	}
	if cleanup, err := agent.SetupLogging(cfg); err != nil {
		slog.Warn("file logging disabled", "err", err)
	} else {
		defer cleanup()
	}

	slog.Info("roost-agent starting", "version", version, "server", endpoint, "update_channel", channel)
	agent.New(cfg).Run(ctx)
	slog.Info("roost-agent stopped")
}
