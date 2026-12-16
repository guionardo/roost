//go:build !windows

package agent

import (
	"context"
	"errors"
)

func setIdleStateDir(string) {}

func RunIdleHelper(context.Context, string) error {
	return errors.New("idle helper is only supported on Windows")
}
