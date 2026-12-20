//go:build !linux && !darwin && !windows

package agent

import (
	"context"
	"errors"
)

func platformForeground(context.Context) (string, error) {
	return "", errors.New("foreground detection unsupported on this OS")
}
