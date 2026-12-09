package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/guionardo/roost/internal/server"
)

var version = "dev"

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	dataPath := flag.String("data", "data/control.json", "control store path")
	metricsAddr := flag.String("metrics-addr", "127.0.0.1:9091", "Prometheus metrics listen address (empty disables)")
	agentsDir := flag.String("agents-dir", "agents", "directory with agent binaries and installers")
	adminUser := flag.String("admin-user", "", "bootstrap admin username")
	adminPass := flag.String("admin-pass", "", "bootstrap admin password")
	flag.Parse()

	debug.SetGCPercent(50)
	debug.SetMemoryLimit(64 << 20)
	server.Version = version

	store, err := server.OpenStore(*dataPath)
	if err != nil {
		slog.Error("open control store", "err", err)
		os.Exit(1)
	}
	if *adminUser != "" && *adminPass != "" {
		created, err := store.EnsureUser(*adminUser, *adminPass)
		if err != nil {
			slog.Error("bootstrap admin", "err", err)
			os.Exit(1)
		}
		if created {
			slog.Info("bootstrap admin created", "username", *adminUser)
		}
	}
	if !store.HasUsers() {
		slog.Warn("no dashboard users; pass -admin-user and -admin-pass to create one")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := server.New(store)
	srv.AgentsDir = *agentsDir
	go store.Run(ctx.Done(), 5*time.Minute)

	if *metricsAddr != "" {
		ms := &http.Server{
			Addr:              *metricsAddr,
			Handler:           srv.MetricsHandler(),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			if err := ms.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				slog.Error("metrics server", "err", err)
			}
		}()
		go func() {
			<-ctx.Done()
			_ = ms.Shutdown(context.Background())
		}()
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(sh)
	}()

	slog.Info("roost listening", "addr", *addr, "metrics", *metricsAddr, "version", version)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("http server", "err", err)
		os.Exit(1)
	}
}
