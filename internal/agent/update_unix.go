//go:build !windows

package agent

import (
	"os"
	"syscall"
)

func canSelfUpdate() bool { return true }

func idleHelperPath(string) (string, bool) { return "", false }

func replaceExecutable(exe, tmp string) error {
	if err := os.Rename(tmp, exe); err != nil {
		return err
	}
	return syscall.Exec(exe, append([]string{exe}, os.Args[1:]...), os.Environ())
}
