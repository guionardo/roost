package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/guionardo/roost/internal/protocol"
)

const (
	defaultTransferMaxBytes int64 = 100 << 20
	transferChunkSize             = 64 << 10
)

var (
	errOutsideRoots        = errors.New("path is outside configured transfer roots")
	errInvalidTransferPath = errors.New("invalid transfer path")
)

func ParseTransferMaxBytes(value string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, fmt.Errorf("transfer max bytes must be positive")
	}
	return n, nil
}

func NormalizeTransferRoots(roots []string) []string {
	seen := make(map[string]struct{}, len(roots))
	out := make([]string, 0, len(roots))
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		if _, ok := seen[abs]; ok {
			continue
		}
		seen[abs] = struct{}{}
		out = append(out, abs)
	}
	return out
}

func (m *fileManager) resolveRoot(requested string) (*os.Root, string, string, error) {
	if m == nil {
		return nil, "", "", fmt.Errorf("%w: no transfer roots configured", errOutsideRoots)
	}
	roots := m.effectiveRoots()
	if len(roots) == 0 {
		return nil, "", "", fmt.Errorf("%w: no transfer roots configured", errOutsideRoots)
	}
	if requested == "" || strings.ContainsRune(requested, 0) || !filepath.IsAbs(requested) {
		return nil, "", "", fmt.Errorf("%w: path must be absolute", errInvalidTransferPath)
	}
	clean := filepath.Clean(requested)
	bestIdx := -1
	bestRel := ""
	bestLen := -1
	for i, root := range roots {
		rel, err := filepath.Rel(root, clean)
		if err != nil || filepath.IsAbs(rel) {
			continue
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if len(root) > bestLen {
			bestIdx, bestRel, bestLen = i, rel, len(root)
		}
	}
	if bestIdx < 0 {
		return nil, "", "", fmt.Errorf("%w: %s", errOutsideRoots, requested)
	}
	rootPath := roots[bestIdx]
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, "", "", err
	}
	return root, bestRel, rootPath, nil
}

func validateTransferName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.ContainsRune(name, 0) {
		return fmt.Errorf("%w: invalid file name", errInvalidTransferPath)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: invalid file name", errInvalidTransferPath)
		}
	}
	return nil
}

func fileErrorCode(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, errOutsideRoots):
		return protocol.FileErrOutsideRoots
	case errors.Is(err, errInvalidTransferPath):
		return protocol.FileErrInvalid
	case errors.Is(err, os.ErrNotExist), errors.Is(err, fs.ErrNotExist):
		return protocol.FileErrNotFound
	case errors.Is(err, os.ErrPermission), errors.Is(err, fs.ErrPermission):
		return protocol.FileErrPermission
	case errors.Is(err, fs.ErrExist):
		return protocol.FileErrExists
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "escapes") || strings.Contains(lower, "outside root") {
		return protocol.FileErrOutsideRoots
	}
	if strings.Contains(lower, "invalid argument") || strings.Contains(lower, "invalid name") || strings.Contains(lower, "reserved") {
		return protocol.FileErrInvalid
	}
	return protocol.FileErrIO
}

func joinRel(rel, name string) string {
	if rel == "." || rel == "" {
		return name
	}
	return filepath.Join(rel, name)
}

func absoluteUnderRoot(rootPath, rel string) string {
	if rel == "." {
		return rootPath
	}
	return filepath.Join(rootPath, rel)
}
