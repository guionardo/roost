package main

import (
	"cmp"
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
	server := flag.String("server", cmp.Or(os.Getenv("ROOST_SERVER"), "http://127.0.0.1:8080"), "server base URL or agent WebSocket URL")
	token := flag.String("token", os.Getenv("ROOST_TOKEN"), "machine token (or ROOST_TOKEN)")
	heartbeat := flag.Duration("heartbeat", 10*time.Second, "heartbeat interval")
	metrics := flag.Duration("metrics", 30*time.Second, "metrics interval")
	noUpdate := flag.Bool("no-update", false, "disable agent self-update")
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
