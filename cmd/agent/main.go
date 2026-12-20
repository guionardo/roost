package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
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
	if len(os.Args) > 1 && os.Args[1] == "transfer-roots" {
		os.Exit(agent.RunTransferRootsCLI(os.Args[2:], os.Stdout, os.Stderr))
	}
	server := flag.String("server", cmp.Or(os.Getenv("ROOST_SERVER"), "http://127.0.0.1:8080"), "server base URL or agent WebSocket URL")
	token := flag.String("token", os.Getenv("ROOST_TOKEN"), "machine token (or ROOST_TOKEN)")
	heartbeat := flag.Duration("heartbeat", 10*time.Second, "heartbeat interval")
	metrics := flag.Duration("metrics", 30*time.Second, "metrics interval")
	noUpdate := flag.Bool("no-update", false, "disable agent self-update")
	updateChannel := flag.String("update-channel", cmp.Or(os.Getenv("ROOST_UPDATE_CHANNEL"), "stable"), "update channel: stable or beta")
	smartctl := flag.String("smartctl", os.Getenv("ROOST_SMARTCTL"), "path to smartctl for optional SMART polling (or ROOST_SMARTCTL)")
	smartInterval := flag.String("smart-interval", cmp.Or(os.Getenv("ROOST_SMART_INTERVAL"), "30m"), "SMART polling interval, 0 disables (or ROOST_SMART_INTERVAL)")
	var transferRoots []string
	for root := range strings.SplitSeq(os.Getenv("ROOST_TRANSFER_ROOTS"), string(os.PathListSeparator)) {
		if strings.TrimSpace(root) != "" {
			transferRoots = append(transferRoots, root)
		}
	}
	flag.Func("transfer-root", "allowed file transfer root directory (repeatable; or ROOST_TRANSFER_ROOTS path list)", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("empty transfer root")
		}
		transferRoots = append(transferRoots, value)
		return nil
	})
	transferMaxBytes := flag.String("transfer-max-bytes", cmp.Or(os.Getenv("ROOST_TRANSFER_MAX_BYTES"), "104857600"), "maximum file transfer size in bytes (or ROOST_TRANSFER_MAX_BYTES)")
	transferRootsFile := flag.String("transfer-roots-file", os.Getenv("ROOST_TRANSFER_ROOTS_FILE"), "editable transfer roots JSON file (or ROOST_TRANSFER_ROOTS_FILE)")
	logFile := flag.String("log-file", os.Getenv("ROOST_LOG_FILE"), "agent log file (default is per-OS)")
	logMaxSize := flag.Int64("log-max-size", 2<<20, "maximum log file size in bytes")
	logBackups := flag.Int("log-backups", 3, "number of rotated log files to keep")
	status := flag.Bool("status", false, "print local agent status and exit")
	idleHelper := flag.Bool("idle-helper", false, "run the interactive-session idle helper (Windows)")
	idleDir := flag.String("idle-dir", os.Getenv("ROOST_IDLE_DIR"), "directory for the Windows idle helper state (default next to the log file)")
	statusFile := flag.String("status-file", os.Getenv("ROOST_STATUS_FILE"), "local runtime status file (default next to the log file)")
	flag.Parse()

	selectedLog := *logFile
	if selectedLog == "" {
		selectedLog = agent.DefaultLogPath()
	}
	selectedStatus := *statusFile
	if selectedStatus == "" {
		selectedStatus = agent.DefaultStatusPath(selectedLog)
	}
	selectedIdleDir := *idleDir
	if selectedIdleDir == "" {
		selectedIdleDir = agent.DefaultIdleDir(selectedLog)
	}

	if *status {
		fmt.Print(agent.FormatStatus(agent.StatusOptions{
			StatusFile:   selectedStatus,
			LogFile:      selectedLog,
			Server:       *server,
			Channel:      *updateChannel,
			Version:      version,
			TokenPresent: *token != "",
		}))
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *idleHelper {
		if err := agent.RunIdleHelper(ctx, selectedIdleDir); err != nil {
			slog.Error("idle helper", "err", err)
			stop()
			os.Exit(1)
		}
		return
	}

	smartEvery, err := agent.ParseSmartInterval(*smartInterval)
	if err != nil {
		slog.Error("invalid smart interval", "value", *smartInterval, "err", err)
		os.Exit(2)
	}
	transferMax, err := agent.ParseTransferMaxBytes(*transferMaxBytes)
	if err != nil {
		slog.Error("invalid transfer max bytes", "value", *transferMaxBytes, "err", err)
		os.Exit(2)
	}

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

	cfg := agent.Config{
		ServerURL:         endpoint,
		Token:             *token,
		Heartbeat:         *heartbeat,
		Metrics:           *metrics,
		Version:           version,
		DisableUpdate:     *noUpdate,
		UpdateChannel:     channel,
		LogFile:           selectedLog,
		LogMaxSize:        *logMaxSize,
		LogBackups:        *logBackups,
		StatusFile:        selectedStatus,
		IdleDir:           selectedIdleDir,
		SmartctlPath:      *smartctl,
		SmartInterval:     smartEvery,
		TransferRoots:     transferRoots,
		TransferMaxBytes:  transferMax,
		TransferRootsFile: cmp.Or(*transferRootsFile, agent.DefaultTransferRootsPath(selectedLog)),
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
