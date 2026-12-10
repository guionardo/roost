//go:build windows

package agent

import (
	"fmt"
	"os"
)

const windowsRestartExitCode = 1

func init() {
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}

func canSelfUpdate() bool { return true }

// replaceExecutable swaps the running binary and exits. The installer configures
// the scheduled task to restart the agent when it exits non-zero.
func replaceExecutable(exe, tmp string) error {
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf("rename running executable: %w", err)
	}
	if err := os.Rename(tmp, exe); err != nil {
		_ = os.Rename(old, exe)
		return fmt.Errorf("install new executable: %w", err)
	}
	os.Exit(windowsRestartExitCode)
	return nil
}
