package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "control.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Flush() })
	return s, path
}

func TestStoreUsersAndMachines(t *testing.T) {
	s, path := openTemp(t)

	created, err := s.EnsureUser("admin", "secret")
	if err != nil || !created {
		t.Fatalf("EnsureUser: created=%v err=%v", created, err)
	}
	if again, err := s.EnsureUser("admin", "other"); err != nil || again {
		t.Fatalf("EnsureUser duplicate: created=%v err=%v", again, err)
	}
	if !s.CheckUser("admin", "secret") {
		t.Fatal("CheckUser should accept valid password")
	}
	if s.CheckUser("admin", "wrong") {
		t.Fatal("CheckUser should reject wrong password")
	}

	m, token, err := s.AddMachine("box-1")
	if err != nil || token == "" || m.ID == "" {
		t.Fatalf("AddMachine: %+v token=%q err=%v", m, token, err)
	}
	got, ok := s.MachineByToken(token)
	if !ok || got.ID != m.ID {
		t.Fatalf("MachineByToken: ok=%v got=%+v", ok, got)
	}
	if _, ok := s.MachineByToken("nope"); ok {
		t.Fatal("MachineByToken should reject unknown token")
	}

	s.UpdateAgent(m.ID, protocol.Register{
		MachineID: m.ID, Hostname: "box", OS: "linux", Arch: "arm", Version: "1.0",
		ServerURL: "wss://roost.example/agent/ws",
	})
	if err := s.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	if strings.Contains(string(raw), token) {
		t.Fatal("plaintext token must not be persisted")
	}

	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if !reopened.CheckUser("admin", "secret") {
		t.Fatal("user should survive reopen")
	}
	var found *Machine
	for _, mm := range reopened.Machines() {
		if mm.ID == m.ID {
			found = new(mm)
		}
	}
	if found == nil || found.Hostname != "box" || found.LastSeen == 0 || found.ServerURL != "wss://roost.example/agent/ws" {
		t.Fatalf("machine not persisted correctly: %+v", found)
	}

	ok, err = reopened.RemoveMachine(m.ID)
	if err != nil || !ok {
		t.Fatalf("RemoveMachine: ok=%v err=%v", ok, err)
	}
	if len(reopened.Machines()) != 0 {
		t.Fatal("machine should be removed")
	}
}

func TestStoreRegenerateToken(t *testing.T) {
	s, path := openTemp(t)
	m, old, err := s.AddMachine("box")
	if err != nil || old == "" {
		t.Fatalf("AddMachine: %v", err)
	}
	fresh, ok, err := s.RegenerateToken(m.ID)
	if err != nil || !ok || fresh == "" || fresh == old {
		t.Fatalf("RegenerateToken: ok=%v err=%v", ok, err)
	}
	if _, ok := s.MachineByToken(old); ok {
		t.Fatal("old token should be invalid")
	}
	if got, ok := s.MachineByToken(fresh); !ok || got.ID != m.ID {
		t.Fatal("new token should resolve to the machine")
	}
	if _, ok, _ := s.RegenerateToken("missing"); ok {
		t.Fatal("unknown machine should not regenerate")
	}

	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if _, ok := reopened.MachineByToken(fresh); !ok {
		t.Fatal("new token should survive reopen")
	}
	if _, ok := reopened.MachineByToken(old); ok {
		t.Fatal("old token must not survive reopen")
	}
}

func TestStoreJWTSecretIsStable(t *testing.T) {
	s, path := openTemp(t)
	first := string(s.JWTSecret())
	if len(first) == 0 {
		t.Fatal("jwt secret should be generated")
	}
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if string(reopened.JWTSecret()) != first {
		t.Fatal("jwt secret should be stable across restarts")
	}
}

func TestStoreChangePassword(t *testing.T) {
	s, path := openTemp(t)
	if _, err := s.EnsureUser("admin", "oldpass1"); err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	if ok, err := s.ChangePassword("admin", "wrongpass", "newpass123"); err != nil || ok {
		t.Fatalf("wrong current: ok=%v err=%v", ok, err)
	}
	firstSecret := string(s.JWTSecret())
	if ok, err := s.ChangePassword("admin", "oldpass1", "newpass123"); err != nil || !ok {
		t.Fatalf("ChangePassword: ok=%v err=%v", ok, err)
	}
	if s.CheckUser("admin", "oldpass1") || !s.CheckUser("admin", "newpass123") {
		t.Fatal("password should be replaced")
	}
	if string(s.JWTSecret()) == firstSecret {
		t.Fatal("jwt secret should rotate")
	}

	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if !reopened.CheckUser("admin", "newpass123") {
		t.Fatal("new password should survive reopen")
	}
}

func TestStoreLoginAttemptsPersist(t *testing.T) {
	s, path := openTemp(t)
	attempts := map[string]LoginAttempt{"192.0.2.1": {Count: 3, Reset: time.Now().Add(time.Minute).Unix()}}
	if err := s.SaveLoginAttempts(attempts); err != nil {
		t.Fatalf("SaveLoginAttempts: %v", err)
	}
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	got := reopened.LoginAttempts()["192.0.2.1"]
	if got.Count != 3 || got.Reset != attempts["192.0.2.1"].Reset {
		t.Fatalf("attempts not persisted: %+v", got)
	}
}

func TestStoreTerminalAllowlist(t *testing.T) {
	s, _ := openTemp(t)
	m, _, err := s.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	if m.TerminalAllowed {
		t.Fatal("terminal should be disabled by default")
	}
	ok, err := s.SetTerminalAllowed(m.ID, true)
	if err != nil || !ok {
		t.Fatalf("SetTerminalAllowed: ok=%v err=%v", ok, err)
	}
	got, found := s.Machine(m.ID)
	if !found || !got.TerminalAllowed {
		t.Fatalf("terminal allowlist not updated: %+v found=%v", got, found)
	}
}
