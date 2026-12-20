package agent

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/guionardo/roost/internal/protocol"
)

func TestHTTPBase(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"ws://host:8080/agent/ws", "http://host:8080"},
		{"wss://host/agent/ws", "https://host"},
		{"http://host:1", "http://host:1"},
		{"https://host/", "https://host"},
	}
	for _, tc := range cases {
		got, err := httpBase(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("httpBase(%q) = %q,%v; want %q", tc.in, got, err, tc.want)
		}
	}
	if _, err := httpBase("ftp://host"); err == nil {
		t.Fatal("unsupported scheme should error")
	}
}

func TestUpdateKeyFor(t *testing.T) {
	cases := []struct{ goos, goarch, want string }{
		{"linux", "arm", "linux/armv7"},
		{"linux", "amd64", "linux/amd64"},
		{"darwin", "arm64", "darwin/arm64"},
		{"windows", "amd64", "windows/amd64"},
	}
	for _, tc := range cases {
		if got := updateKeyFor(tc.goos, tc.goarch); got != tc.want {
			t.Errorf("updateKeyFor(%q,%q) = %q; want %q", tc.goos, tc.goarch, got, tc.want)
		}
	}
}

func TestTriggerUpdateCheck(t *testing.T) {
	a := New(Config{})
	a.triggerUpdateCheck("req1")
	select {
	case id := <-a.updateTrigger:
		if id != "req1" {
			t.Fatalf("id = %q", id)
		}
	default:
		t.Fatal("update check was not queued")
	}
}

func TestSendUpdateStatusReportsBackgroundChecks(t *testing.T) {
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.json")
	a := New(Config{Version: "v1", ServerURL: "ws://example/agent/ws", StatusFile: statusPath})
	var gotID string
	var got protocol.UpdateStatus
	called := false
	a.statusMu.Lock()
	a.statusWrite = func(typ, id string, v any) error {
		called = true
		gotID = id
		got = v.(protocol.UpdateStatus)
		return nil
	}
	a.statusMu.Unlock()
	a.sendUpdateStatus("", protocol.UpdateStatus{Status: "failed", Current: "v1", Target: "v2", Error: "boom"})
	if !called || gotID != "" || got.Status != "failed" || got.Error != "boom" {
		t.Fatalf("reported = %v id=%q status=%+v", called, gotID, got)
	}
	data, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	if !bytes.Contains(data, []byte(`"update_status": "failed"`)) || !bytes.Contains(data, []byte(`"update_error": "boom"`)) {
		t.Fatalf("status file missing update failure:\n%s", data)
	}
}

func TestUpdateSequenceState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-update.seq")
	if got, err := readUpdateSequence(path); err != nil || got != 0 {
		t.Fatalf("missing sequence = %d, %v", got, err)
	}
	if err := writeUpdateSequence(path, 42); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got, err := readUpdateSequence(path); err != nil || got != 42 {
		t.Fatalf("sequence = %d, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("bad"), 0o600); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	if _, err := readUpdateSequence(path); err == nil {
		t.Fatal("corrupt sequence should error")
	}
}

func TestUpdateChannelSelection(t *testing.T) {
	cases := []struct {
		value     string
		channel   string
		stateName string
	}{
		{"", "stable", "agent-update.seq"},
		{"stable", "stable", "agent-update.seq"},
		{"BETA", "beta", "agent-update-beta.seq"},
		{" beta ", "beta", "agent-update-beta.seq"},
	}
	for _, tc := range cases {
		cfg := Config{UpdateChannel: tc.value}
		if got := updateChannel(cfg); got != tc.channel {
			t.Errorf("updateChannel(%q) = %q; want %q", tc.value, got, tc.channel)
		}
		if got := updateStateName(tc.channel); got != tc.stateName {
			t.Errorf("updateStateName(%q) = %q; want %q", tc.channel, got, tc.stateName)
		}
	}
}

func TestUpdateAction(t *testing.T) {
	cases := []struct {
		name      string
		sequence  int64
		stored    int64
		manifest  string
		current   string
		want      string
		wantError bool
	}{
		{"missing", 0, 0, "v1", "v1", "", true},
		{"older", 5, 6, "v1", "v2", "", true},
		{"same current", 6, 6, "v1", "v1", "up_to_date", false},
		{"retry same sequence", 6, 6, "v1", "v2", "update", false},
		{"newer current", 7, 6, "v1", "v1", "update", false},
		{"newer version", 7, 6, "v2", "v1", "update", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := updateAction(tc.sequence, tc.stored, tc.manifest, tc.current)
			if (err != nil) != tc.wantError {
				t.Fatalf("err = %v, wantError %v", err, tc.wantError)
			}
			if got != tc.want {
				t.Fatalf("action = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFileSHA256Matches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "helper.exe")
	if err := os.WriteFile(path, []byte("helper-binary"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	sum := sha256.Sum256([]byte("helper-binary"))
	if !fileSHA256Matches(path, hex.EncodeToString(sum[:])) {
		t.Fatal("matching sha should be accepted")
	}
	if fileSHA256Matches(path, strings.Repeat("0", 64)) {
		t.Fatal("different sha must be rejected")
	}
	if fileSHA256Matches(filepath.Join(t.TempDir(), "missing"), hex.EncodeToString(sum[:])) {
		t.Fatal("missing file must not match")
	}
}

func TestVerifyManifest(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	old := UpdatePublicKey
	UpdatePublicKey = base64.StdEncoding.EncodeToString(pub)
	t.Cleanup(func() { UpdatePublicKey = old })

	manifest := protocol.AgentManifest{
		Version:  "v1",
		Sequence: 123,
		Assets:   map[string]protocol.AgentAsset{"linux/amd64": {File: "agent", SHA256: "abc"}},
	}
	payload, err := manifest.SignedBytes()
	if err != nil {
		t.Fatalf("SignedBytes: %v", err)
	}
	sequencePayload, err := manifest.SequenceBytes()
	if err != nil {
		t.Fatalf("SequenceBytes: %v", err)
	}
	manifest.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
	manifest.SequenceSignature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sequencePayload))
	if err := verifyManifest(manifest); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}

	tampered := manifest
	tampered.Version = "v2"
	if err := verifyManifest(tampered); err == nil {
		t.Fatal("tampered manifest accepted")
	}

	tamperedSequence := manifest
	tamperedSequence.Sequence = 124
	if err := verifyManifest(tamperedSequence); err == nil {
		t.Fatal("tampered sequence accepted")
	}

	unsigned := manifest
	unsigned.Signature = ""
	if err := verifyManifest(unsigned); err == nil {
		t.Fatal("unsigned manifest accepted")
	}
}

func TestLegacyManifestPayloadCompatibility(t *testing.T) {
	legacy := protocol.AgentManifest{
		Version: "v1",
		Assets:  map[string]protocol.AgentAsset{"linux/amd64": {File: "agent", SHA256: "abc"}},
	}
	withSequence := legacy
	withSequence.Sequence = 123
	withSequence.SequenceSignature = "ignored"
	a, err := legacy.SignedBytes()
	if err != nil {
		t.Fatalf("legacy SignedBytes: %v", err)
	}
	b, err := withSequence.SignedBytes()
	if err != nil {
		t.Fatalf("sequence SignedBytes: %v", err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("legacy payload changed:\n%s\n%s", a, b)
	}
	oldPayload, err := json.Marshal(struct {
		Version string                         `json:"version"`
		Assets  map[string]protocol.AgentAsset `json:"assets"`
	}{legacy.Version, legacy.Assets})
	if err != nil {
		t.Fatalf("legacy struct: %v", err)
	}
	if !bytes.Equal(a, oldPayload) {
		t.Fatalf("old agent payload mismatch:\n%s\n%s", a, oldPayload)
	}
}
