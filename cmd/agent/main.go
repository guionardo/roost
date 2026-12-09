package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/guionardo/roost/internal/agent"
)

var version = "dev"

func main() {
	server := flag.String("server", "http://127.0.0.1:8080", "server base URL or agent WebSocket URL")
	token := flag.String("token", "", "machine token")
	heartbeat := flag.Duration("heartbeat", 10*time.Second, "heartbeat interval")
	metrics := flag.Duration("metrics", 30*time.Second, "metrics interval")
	noUpdate := flag.Bool("no-update", false, "disable agent self-update")
	flag.Parse()

	if *token == "" {
		slog.Error("missing -token")
		os.Exit(2)
	}
	endpoint, err := agent.ResolveURL(*server)
	if err != nil {
		slog.Error("invalid server URL", "err", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	slog.Info("roost-agent starting", "version", version, "server", endpoint)
	agent.New(agent.Config{
		ServerURL:     endpoint,
		Token:         *token,
		Heartbeat:     *heartbeat,
		Metrics:       *metrics,
		Version:       version,
		DisableUpdate: *noUpdate,
	}).Run(ctx)
}
