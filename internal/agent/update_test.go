package agent

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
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

func TestVerifyManifest(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	old := UpdatePublicKey
	UpdatePublicKey = base64.StdEncoding.EncodeToString(pub)
	t.Cleanup(func() { UpdatePublicKey = old })

	manifest := protocol.AgentManifest{
		Version: "v1",
		Assets:  map[string]protocol.AgentAsset{"linux/amd64": {File: "agent", SHA256: "abc"}},
	}
	payload, err := manifest.SignedBytes()
	if err != nil {
		t.Fatalf("SignedBytes: %v", err)
	}
	manifest.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
	if err := verifyManifest(manifest); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}

	tampered := manifest
	tampered.Version = "v2"
	if err := verifyManifest(tampered); err == nil {
		t.Fatal("tampered manifest accepted")
	}

	unsigned := manifest
	unsigned.Signature = ""
	if err := verifyManifest(unsigned); err == nil {
		t.Fatal("unsigned manifest accepted")
	}
}
