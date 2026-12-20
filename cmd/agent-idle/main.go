package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/guionardo/roost/internal/agent"
)

func main() {
	logFile := flag.String("log-file", os.Getenv("ROOST_LOG_FILE"), "agent log file (used to derive the default idle state directory)")
	idleDir := flag.String("idle-dir", os.Getenv("ROOST_IDLE_DIR"), "directory for the idle state file")
	flag.Parse()

	selectedLog := *logFile
	if selectedLog == "" {
		selectedLog = agent.DefaultLogPath()
	}
	dir := *idleDir
	if dir == "" {
		dir = agent.DefaultIdleDir(selectedLog)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := agent.RunIdleHelper(ctx, dir); err != nil {
		os.Exit(1)
	}
}
