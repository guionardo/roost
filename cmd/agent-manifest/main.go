package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/guionardo/roost/internal/protocol"
)

func assetKey(name string) (string, bool) {
	const prefix = "roost-agent_"
	if !strings.HasPrefix(name, prefix) {
		return "", false
	}
	key := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".exe")
	parts := strings.SplitN(key, "_", 2)
	if len(parts) != 2 {
		return "", false
	}
	return parts[0] + "/" + parts[1], true
}

func main() {
	version := flag.String("version", "dev", "agent version")
	dir := flag.String("dir", "dist", "directory with agent binaries")
	out := flag.String("out", "dist/manifest.json", "output manifest path")
	flag.Parse()

	entries, err := os.ReadDir(*dir)
	if err != nil {
		fatal("read dir: %v", err)
	}
	manifest := protocol.AgentManifest{
		Version: *version,
		Assets:  map[string]protocol.AgentAsset{},
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		key, ok := assetKey(entry.Name())
		if !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(*dir, entry.Name()))
		if err != nil {
			fatal("read %s: %v", entry.Name(), err)
		}
		sum := sha256.Sum256(data)
		manifest.Assets[key] = protocol.AgentAsset{
			File:   entry.Name(),
			SHA256: hex.EncodeToString(sum[:]),
		}
	}
	if len(manifest.Assets) == 0 {
		fatal("no agent binaries found in %s", *dir)
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		fatal("marshal: %v", err)
	}
	if err := os.WriteFile(*out, append(body, '\n'), 0o644); err != nil {
		fatal("write %s: %v", *out, err)
	}
	fmt.Printf("wrote %s with %d assets (version %s)\n", *out, len(manifest.Assets), *version)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
