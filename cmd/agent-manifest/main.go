package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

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
	signingKey := flag.String("signing-key", "", "Ed25519 private key file (base64, 64 bytes)")
	genKey := flag.String("gen-key", "", "generate an Ed25519 key pair at this path and print the public key")
	sequence := flag.Int64("sequence", 0, "monotonic manifest sequence (default UnixNano)")
	flag.Parse()

	if *genKey != "" {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			fatal("generate key: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(*genKey), 0o700); err != nil {
			fatal("create key directory: %v", err)
		}
		body := base64.StdEncoding.EncodeToString(priv) + "\n"
		if err := os.WriteFile(*genKey, []byte(body), 0o600); err != nil {
			fatal("write key: %v", err)
		}
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
		return
	}
	if *sequence == 0 {
		*sequence = time.Now().UnixNano()
	}

	var key ed25519.PrivateKey
	if *signingKey != "" {
		raw, err := os.ReadFile(*signingKey)
		if err != nil {
			fatal("read signing key: %v", err)
		}
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(decoded) != ed25519.PrivateKeySize {
			fatal("signing key must be base64 of %d bytes", ed25519.PrivateKeySize)
		}
		key = ed25519.PrivateKey(decoded)
	}

	entries, err := os.ReadDir(*dir)
	if err != nil {
		fatal("read dir: %v", err)
	}
	manifest := protocol.AgentManifest{
		Version:  *version,
		Sequence: *sequence,
		Assets:   map[string]protocol.AgentAsset{},
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		asset, ok := assetKey(entry.Name())
		if !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(*dir, entry.Name()))
		if err != nil {
			fatal("read %s: %v", entry.Name(), err)
		}
		sum := sha256.Sum256(data)
		manifest.Assets[asset] = protocol.AgentAsset{
			File:   entry.Name(),
			SHA256: hex.EncodeToString(sum[:]),
		}
	}
	if len(manifest.Assets) == 0 {
		fatal("no agent binaries found in %s", *dir)
	}
	if key != nil {
		payload, err := manifest.SignedBytes()
		if err != nil {
			fatal("marshal signed payload: %v", err)
		}
		manifest.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload))
		sequencePayload, err := manifest.SequenceBytes()
		if err != nil {
			fatal("marshal sequence payload: %v", err)
		}
		manifest.SequenceSignature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, sequencePayload))
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		fatal("marshal: %v", err)
	}
	if err := os.WriteFile(*out, append(body, '\n'), 0o644); err != nil {
		fatal("write %s: %v", *out, err)
	}
	signed := "unsigned"
	if manifest.Signature != "" {
		signed = "signed"
	}
	fmt.Printf("wrote %s with %d assets (version %s, sequence %d, %s)\n", *out, len(manifest.Assets), *version, manifest.Sequence, signed)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
