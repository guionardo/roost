//go:build darwin

package agent

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// platformForeground asks launch services for the frontmost application name.
// It returns the application name only, never window titles or documents.
func platformForeground(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "lsappinfo", "front").Output()
	if err != nil {
		return "", fmt.Errorf("lsappinfo front: %w", err)
	}
	asn := strings.TrimSpace(string(out))
	if asn == "" || !strings.HasPrefix(asn, "ASN:") {
		return "", errors.New("no front application")
	}
	info, err := exec.CommandContext(ctx, "lsappinfo", "info", "-only", "name", asn).Output()
	if err != nil {
		return "", fmt.Errorf("lsappinfo info: %w", err)
	}
	return parseLSAppInfoName(info)
}

func parseLSAppInfoName(data []byte) (string, error) {
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if _, after, ok := strings.Cut(line, `"name"="`); ok {
			if end := strings.IndexByte(after, '"'); end > 0 {
				return after[:end], nil
			}
		}
		if strings.HasPrefix(line, `"`) {
			rest := line[1:]
			if end := strings.IndexByte(rest, '"'); end > 0 {
				return rest[:end], nil
			}
		}
	}
	return "", errors.New("lsappinfo output has no application name")
}
