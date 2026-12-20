package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

var errAgentServerURLChanged = errors.New("agent server URL changed")

var probeAgentServerURL = defaultProbeAgentServerURL

func DefaultServerURLFile(logFile string) string {
	if logFile == "" {
		logFile = defaultLogPath()
	}
	return filepath.Join(filepath.Dir(logFile), "server-url.json")
}

type serverURLFile struct {
	URL string `json:"url"`
}

func LoadServerURLFile(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return "", nil
	}
	var file serverURLFile
	if err := json.Unmarshal(data, &file); err != nil {
		return "", fmt.Errorf("decode server URL file: %w", err)
	}
	if strings.TrimSpace(file.URL) == "" {
		return "", nil
	}
	return ResolveURL(file.URL)
}

func SaveServerURLFile(path, rawURL string) error {
	if path == "" {
		return fmt.Errorf("server URL file path is empty")
	}
	endpoint, err := ResolveURL(rawURL)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(serverURLFile{URL: endpoint}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func defaultProbeAgentServerURL(endpoint, token string) error {
	base, err := httpBase(endpoint)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	probeURL := base + "/agent/probe"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("probe %s: %w", probeURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("target server rejected the machine token")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("probe returned %s", resp.Status)
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil || body.Status != "ok" {
		return fmt.Errorf("target is not a Roost server")
	}
	return nil
}

func (a *Agent) currentServerURL() string {
	a.serverMu.RLock()
	defer a.serverMu.RUnlock()
	return a.serverURL
}

func (a *Agent) setServerURL(endpoint string) {
	a.serverMu.Lock()
	a.serverURL = endpoint
	a.serverMu.Unlock()
}

func (a *Agent) applyServerURL(raw string) protocol.ServerURLResult {
	previous := a.currentServerURL()
	endpoint, err := ResolveURL(raw)
	if err != nil {
		return protocol.ServerURLResult{Previous: previous, Code: protocol.FileErrInvalid, Error: err.Error()}
	}
	if err := probeAgentServerURL(endpoint, a.cfg.Token); err != nil {
		return protocol.ServerURLResult{Previous: previous, Code: protocol.FileErrIO, Error: err.Error()}
	}
	if err := SaveServerURLFile(a.cfg.ServerURLFile, endpoint); err != nil {
		return protocol.ServerURLResult{Previous: previous, Code: protocol.FileErrIO, Error: err.Error()}
	}
	a.setServerURL(endpoint)
	if a.status != nil {
		a.status.SetServer(endpoint)
	}
	slog.Info("agent server url changed", "server", endpoint, "previous", previous)
	return protocol.ServerURLResult{URL: endpoint, Previous: previous}
}
