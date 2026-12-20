package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

const updateInterval = 6 * time.Hour

// UpdatePublicKey is the base64 Ed25519 public key trusted for agent manifests.
var UpdatePublicKey = "v9Ca3gM7wzgC95pIBrUibTf1JEu6Z6Oj4R2hCr81uBo="

func (a *Agent) updateLoop(ctx context.Context) {
	if !canSelfUpdate() {
		slog.Info("agent self-update is not supported on this platform")
		return
	}
	ticker := time.NewTicker(updateInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.checkUpdateLogged(ctx, "")
		case id := <-a.updateTrigger:
			a.checkUpdateLogged(ctx, id)
		}
	}
}

func (a *Agent) checkUpdateLogged(ctx context.Context, id string) {
	if err := a.checkUpdate(ctx, id); err != nil {
		slog.Warn("agent update check failed", "err", err)
	}
}

// triggerUpdateCheck asks the update loop to check now. It does not block and
// coalesces bursts into one pending check.
func (a *Agent) triggerUpdateCheck(id string) {
	if a.cfg.DisableUpdate || !canSelfUpdate() {
		return
	}
	slog.Info("update check requested by server")
	select {
	case a.updateTrigger <- id:
	default:
	}
}

func (a *Agent) setStatusWriter(fn func(typ, id string, v any) error) {
	a.statusMu.Lock()
	a.statusWrite = fn
	a.statusMu.Unlock()
}

func (a *Agent) sendUpdateStatus(id string, status protocol.UpdateStatus) {
	a.status.SetUpdate(status)
	a.statusMu.Lock()
	write := a.statusWrite
	a.statusMu.Unlock()
	if write != nil {
		_ = write(protocol.TypeUpdateStatus, id, status)
	}
}

func (a *Agent) checkUpdate(ctx context.Context, id string) error {
	base, err := httpBase(a.currentServerURL())
	if err != nil {
		return a.updateFailed(id, "", err)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	channel := updateChannel(a.cfg)
	manifest, err := fetchManifest(ctx, client, base, channel)
	if err != nil {
		return a.updateFailed(id, "", err)
	}
	if manifest.Version == "" {
		return a.updateFailed(id, "", errors.New("empty manifest version"))
	}
	if manifest.Sequence <= 0 {
		return a.updateFailed(id, manifest.Version, errors.New("manifest sequence is missing"))
	}
	exe, err := os.Executable()
	if err != nil {
		return a.updateFailed(id, manifest.Version, err)
	}
	statePath := filepath.Join(filepath.Dir(exe), updateStateName(channel))
	stored, err := readUpdateSequence(statePath)
	if err != nil {
		return a.updateFailed(id, manifest.Version, fmt.Errorf("read update sequence: %w", err))
	}
	action, err := updateAction(manifest.Sequence, stored, manifest.Version, a.cfg.Version)
	if err != nil {
		return a.updateFailed(id, manifest.Version, err)
	}
	if err := syncIdleHelper(ctx, client, base, channel, manifest, exe); err != nil {
		slog.Warn("idle helper update failed", "err", err)
	}
	if action == "up_to_date" {
		a.sendUpdateStatus(id, protocol.UpdateStatus{
			Status:  "up_to_date",
			Current: a.cfg.Version,
			Target:  manifest.Version,
		})
		return nil
	}
	if manifest.Sequence > stored {
		if err := writeUpdateSequence(statePath, manifest.Sequence); err != nil {
			return a.updateFailed(id, manifest.Version, fmt.Errorf("persist update sequence: %w", err))
		}
	}
	if manifest.Version == a.cfg.Version {
		a.sendUpdateStatus(id, protocol.UpdateStatus{
			Status:  "up_to_date",
			Current: a.cfg.Version,
			Target:  manifest.Version,
		})
		return nil
	}

	a.sendUpdateStatus(id, protocol.UpdateStatus{
		Status:  "updating",
		Current: a.cfg.Version,
		Target:  manifest.Version,
	})
	key := updateKey()
	asset, ok := manifest.Assets[key]
	if !ok {
		return a.updateFailed(id, manifest.Version, fmt.Errorf("no agent asset for %s", key))
	}
	tmp, err := downloadAsset(ctx, client, base, channel, key, asset, exe)
	if err != nil {
		return a.updateFailed(id, manifest.Version, err)
	}
	slog.Info("agent updating", "from", a.cfg.Version, "to", manifest.Version)
	if err := replaceExecutable(exe, tmp); err != nil {
		_ = os.Remove(tmp)
		return a.updateFailed(id, manifest.Version, fmt.Errorf("replace executable: %w", err))
	}
	return nil
}

// syncIdleHelper keeps the Windows interactive-session helper in step with
// signed agent releases so it does not need a separate installer re-run.
func syncIdleHelper(ctx context.Context, client *http.Client, base, channel string, manifest protocol.AgentManifest, exe string) error {
	helperPath, ok := idleHelperPath(exe)
	if !ok {
		return nil
	}
	asset, ok := manifest.Assets["windows/idle"]
	if !ok {
		return nil
	}
	if fileSHA256Matches(helperPath, asset.SHA256) {
		return nil
	}
	tmp, err := downloadAsset(ctx, client, base, channel, "windows/idle", asset, exe)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	old := helperPath + ".old"
	_ = os.Remove(old)
	if err := os.Rename(helperPath, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("rename idle helper: %w", err)
	}
	if err := os.Rename(tmp, helperPath); err != nil {
		_ = os.Rename(old, helperPath)
		return fmt.Errorf("install idle helper: %w", err)
	}
	return nil
}

func fileSHA256Matches(path, want string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want)
}

func readUpdateSequence(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	seq, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid sequence file: %w", err)
	}
	return seq, nil
}

func writeUpdateSequence(path string, seq int64) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.FormatInt(seq, 10)), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (a *Agent) updateFailed(id, target string, err error) error {
	a.sendUpdateStatus(id, protocol.UpdateStatus{
		Status:  "failed",
		Current: a.cfg.Version,
		Target:  target,
		Error:   err.Error(),
	})
	return err
}

func updateAction(sequence, stored int64, manifestVersion, currentVersion string) (string, error) {
	switch {
	case sequence <= 0:
		return "", errors.New("manifest sequence is missing")
	case sequence < stored:
		return "", fmt.Errorf("manifest sequence %d is older than last applied %d", sequence, stored)
	case sequence == stored && manifestVersion == currentVersion:
		return "up_to_date", nil
	default:
		return "update", nil
	}
}

func updateChannel(cfg Config) string {
	if strings.EqualFold(strings.TrimSpace(cfg.UpdateChannel), "beta") {
		return "beta"
	}
	return "stable"
}

func updateStateName(channel string) string {
	if channel == "beta" {
		return "agent-update-beta.seq"
	}
	return "agent-update.seq"
}

func fetchManifest(ctx context.Context, client *http.Client, base, channel string) (protocol.AgentManifest, error) {
	var manifest protocol.AgentManifest
	manifestPath := "manifest.json"
	if channel == "beta" {
		manifestPath = "beta/manifest.json"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/download/agent/"+manifestPath, nil)
	if err != nil {
		return manifest, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return manifest, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return manifest, fmt.Errorf("manifest: %s", resp.Status)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&manifest)
	if err != nil {
		return manifest, err
	}
	if err := verifyManifest(manifest); err != nil {
		return manifest, err
	}
	return manifest, nil
}

func verifyManifest(manifest protocol.AgentManifest) error {
	key, err := base64.StdEncoding.DecodeString(UpdatePublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return errors.New("agent update public key is not configured")
	}
	signature, err := base64.StdEncoding.DecodeString(manifest.Signature)
	if err != nil || len(signature) != ed25519.SignatureSize {
		return errors.New("agent manifest is not signed")
	}
	payload, err := manifest.SignedBytes()
	if err != nil {
		return err
	}
	if !ed25519.Verify(ed25519.PublicKey(key), payload, signature) {
		return errors.New("agent manifest signature is invalid")
	}
	if manifest.Sequence <= 0 {
		return errors.New("agent manifest sequence is missing")
	}
	sequenceSignature, err := base64.StdEncoding.DecodeString(manifest.SequenceSignature)
	if err != nil || len(sequenceSignature) != ed25519.SignatureSize {
		return errors.New("agent manifest sequence is not signed")
	}
	sequencePayload, err := manifest.SequenceBytes()
	if err != nil {
		return err
	}
	if !ed25519.Verify(ed25519.PublicKey(key), sequencePayload, sequenceSignature) {
		return errors.New("agent manifest sequence signature is invalid")
	}
	return nil
}

func downloadAsset(ctx context.Context, client *http.Client, base, channel, key string, asset protocol.AgentAsset, exe string) (string, error) {
	prefix := base + "/download/agent/"
	if channel == "beta" {
		prefix += "beta/"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, prefix+key, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", key, resp.Status)
	}

	tmp, err := os.CreateTemp(filepath.Dir(exe), ".roost-agent-*")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(name)
		}
	}()

	hasher := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(resp.Body, 64<<20))
	if copyErr == nil {
		copyErr = tmp.Sync()
	}
	if closeErr := tmp.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		return "", copyErr
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(sum, asset.SHA256) {
		return "", fmt.Errorf("checksum mismatch for %s", asset.File)
	}
	if err := os.Chmod(name, 0o755); err != nil {
		return "", err
	}
	ok = true
	return name, nil
}

func httpBase(serverURL string) (string, error) {
	u, err := url.Parse(serverURL)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	case "http", "https":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Path = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func updateKeyFor(goos, goarch string) string {
	if goos == "linux" && goarch == "arm" {
		return "linux/armv7"
	}
	return goos + "/" + goarch
}

func updateKey() string {
	return updateKeyFor(runtime.GOOS, runtime.GOARCH)
}
