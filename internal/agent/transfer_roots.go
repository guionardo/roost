package agent

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/guionardo/roost/internal/protocol"
)

const maxTransferRoots = 32

type transferRootsFile struct {
	Roots []string `json:"roots"`
}

func DefaultTransferRootsPath(logFile string) string {
	if logFile == "" {
		logFile = defaultLogPath()
	}
	return filepath.Join(filepath.Dir(logFile), "transfer-roots.json")
}

func LoadTransferRootsFile(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, nil
	}
	var file transferRootsFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("decode transfer roots: %w", err)
	}
	return NormalizeTransferRoots(file.Roots), nil
}

func SaveTransferRootsFile(path string, roots []string) ([]string, error) {
	if path == "" {
		return nil, fmt.Errorf("transfer roots file path is empty")
	}
	normalized := NormalizeTransferRoots(roots)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(transferRootsFile{Roots: normalized}, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	return normalized, nil
}

func ValidateTransferRoots(roots []string) ([]string, error) {
	if len(roots) > maxTransferRoots {
		return nil, fmt.Errorf("%w: at most %d transfer roots", errInvalidTransferPath, maxTransferRoots)
	}
	out := make([]string, 0, len(roots))
	seen := make(map[string]struct{}, len(roots))
	for _, raw := range roots {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.ContainsRune(trimmed, 0) || !filepath.IsAbs(trimmed) {
			return nil, fmt.Errorf("%w: root must be an absolute directory: %q", errInvalidTransferPath, raw)
		}
		clean := filepath.Clean(trimmed)
		info, err := os.Stat(clean)
		if err != nil {
			return nil, fmt.Errorf("root %s: %w", clean, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%w: root is not a directory: %s", errInvalidTransferPath, clean)
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out, nil
}

func mergeTransferRoots(static, persisted []string) []string {
	combined := append(append([]string(nil), static...), persisted...)
	return NormalizeTransferRoots(combined)
}

func (m *fileManager) effectiveRoots() []string {
	persisted, err := LoadTransferRootsFile(m.rootsPath)
	if err != nil {
		return mergeTransferRoots(m.roots, nil)
	}
	return mergeTransferRoots(m.roots, persisted)
}

func (m *fileManager) HandleRoots(env protocol.Envelope) {
	m.rootsMu.Lock()
	defer m.rootsMu.Unlock()
	res := protocol.FileRootsResult{
		Static:   append([]string(nil), m.roots...),
		MaxBytes: m.maxBytes,
	}
	persisted, err := LoadTransferRootsFile(m.rootsPath)
	if err != nil {
		res.Code = fileErrorCode(err)
		res.Error = err.Error()
		_ = m.broadcast(protocol.TypeFileRootsResult, env.ID, res)
		return
	}
	res.Persisted = persisted
	res.Effective = mergeTransferRoots(m.roots, persisted)
	if env.Type == protocol.TypeFileRootsSet {
		var req protocol.FileRootsSetRequest
		if err := protocol.Into(env, &req); err != nil {
			res.Code = protocol.FileErrInvalid
			res.Error = "invalid roots request: " + err.Error()
			_ = m.broadcast(protocol.TypeFileRootsResult, env.ID, res)
			return
		}
		normalized, err := ValidateTransferRoots(req.Roots)
		if err != nil {
			res.Code = fileErrorCode(err)
			res.Error = err.Error()
			_ = m.broadcast(protocol.TypeFileRootsResult, env.ID, res)
			return
		}
		saved, err := SaveTransferRootsFile(m.rootsPath, normalized)
		if err != nil {
			res.Code = fileErrorCode(err)
			res.Error = err.Error()
			_ = m.broadcast(protocol.TypeFileRootsResult, env.ID, res)
			return
		}
		res.Persisted = saved
		res.Effective = mergeTransferRoots(m.roots, saved)
	}
	_ = m.broadcast(protocol.TypeFileRootsResult, env.ID, res)
}

const transferRootsUsage = "usage: roost-agent transfer-roots [-roots-file PATH] [-log-file PATH] list|add <dir>|remove <dir>|clear"

func RunTransferRootsCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("transfer-roots", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootsFile := fs.String("roots-file", os.Getenv("ROOST_TRANSFER_ROOTS_FILE"), "transfer roots JSON file (default next to agent log)")
	logFile := fs.String("log-file", os.Getenv("ROOST_LOG_FILE"), "agent log file used to derive default roots file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, transferRootsUsage)
			return 0
		}
		return 2
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fmt.Fprintln(stderr, transferRootsUsage)
		return 2
	}
	path := *rootsFile
	if path == "" {
		path = DefaultTransferRootsPath(*logFile)
	}
	printRoots := func(roots []string) {
		if len(roots) == 0 {
			fmt.Fprintln(stdout, "(none)")
			return
		}
		for _, root := range roots {
			fmt.Fprintln(stdout, root)
		}
	}
	load := func() ([]string, bool) {
		roots, err := LoadTransferRootsFile(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return nil, false
		}
		return roots, true
	}
	switch rest[0] {
	case "list":
		if len(rest) != 1 {
			fmt.Fprintln(stderr, transferRootsUsage)
			return 2
		}
		roots, ok := load()
		if !ok {
			return 1
		}
		printRoots(roots)
		return 0
	case "add":
		if len(rest) != 2 {
			fmt.Fprintln(stderr, transferRootsUsage)
			return 2
		}
		normalized, err := ValidateTransferRoots([]string{rest[1]})
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		roots, ok := load()
		if !ok {
			return 1
		}
		roots = appendTransferRoot(roots, normalized[0])
		saved, err := SaveTransferRootsFile(path, roots)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		printRoots(saved)
		return 0
	case "remove":
		if len(rest) != 2 {
			fmt.Fprintln(stderr, transferRootsUsage)
			return 2
		}
		target := strings.TrimSpace(rest[1])
		if target == "" || !filepath.IsAbs(target) {
			fmt.Fprintln(stderr, "remove requires an absolute directory")
			return 1
		}
		target = filepath.Clean(target)
		roots, ok := load()
		if !ok {
			return 1
		}
		kept := make([]string, 0, len(roots))
		for _, root := range roots {
			if root != target {
				kept = append(kept, root)
			}
		}
		saved, err := SaveTransferRootsFile(path, kept)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		printRoots(saved)
		return 0
	case "clear":
		if len(rest) != 1 {
			fmt.Fprintln(stderr, transferRootsUsage)
			return 2
		}
		saved, err := SaveTransferRootsFile(path, nil)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		printRoots(saved)
		return 0
	default:
		fmt.Fprintln(stderr, transferRootsUsage)
		return 2
	}
}

func appendTransferRoot(roots []string, root string) []string {
	return NormalizeTransferRoots(append(append([]string(nil), roots...), root))
}
