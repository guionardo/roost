//go:build windows

package agent

import "errors"

func canSelfUpdate() bool { return false }

func replaceExecutable(string, string) error {
	return errors.New("self-update is not supported on windows yet")
}
