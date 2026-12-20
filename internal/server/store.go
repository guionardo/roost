package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/guionardo/roost/internal/protocol"
)

type User struct {
	Username string `json:"username"`
	PassHash string `json:"pass_hash"`
	Created  int64  `json:"created"`
}

type Machine struct {
	ID                  string                 `json:"id"`
	Name                string                 `json:"name"`
	TokenHash           string                 `json:"token_hash"`
	Hostname            string                 `json:"hostname,omitempty"`
	OS                  string                 `json:"os,omitempty"`
	Arch                string                 `json:"arch,omitempty"`
	Version             string                 `json:"version,omitempty"`
	HardwareID          string                 `json:"hardware_id,omitempty"`
	ServerURL           string                 `json:"server_url,omitempty"`
	TerminalAllowed     bool                   `json:"terminal_allowed,omitempty"`
	FileTransferAllowed bool                   `json:"file_transfer_allowed,omitempty"`
	Created             int64                  `json:"created"`
	LastSeen            int64                  `json:"last_seen,omitempty"`
	Update              *protocol.UpdateRecord `json:"update,omitempty"`
}

type LoginAttempt struct {
	Count int   `json:"count"`
	Reset int64 `json:"reset"`
}

type controlData struct {
	Version       int                     `json:"version"`
	JWTSecret     string                  `json:"jwt_secret"`
	Users         []User                  `json:"users"`
	Machines      []Machine               `json:"machines"`
	LoginAttempts map[string]LoginAttempt `json:"login_attempts,omitempty"`
	Maintenance   bool                    `json:"maintenance,omitempty"`
}

// Store is the whole control plane held in memory and persisted as one atomic
// JSON file. last_seen changes stay in memory until the debounced flush.
type Store struct {
	mu    sync.RWMutex
	path  string
	data  controlData
	dirty bool
}

func OpenStore(path string) (*Store, error) {
	s := &Store{path: path}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(b) > 0 {
			if err := json.Unmarshal(b, &s.data); err != nil {
				return nil, err
			}
		}
	case errors.Is(err, os.ErrNotExist):
		s.data.Version = 1
	default:
		return nil, err
	}
	if s.data.Version == 0 {
		s.data.Version = 1
	}
	if s.data.JWTSecret == "" {
		secret, err := randomB64(32)
		if err != nil {
			return nil, err
		}
		s.data.JWTSecret = secret
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func randomB64(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Close flushes pending changes; there is no open handle beyond the file.
func (s *Store) Close() error { return s.Flush() }

func (s *Store) JWTSecret() []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return []byte(s.data.JWTSecret)
}

func (s *Store) HasUsers() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.data.Users) > 0
}

// EnsureUser creates the user if absent. Returns true when it was created.
func (s *Store) EnsureUser(username, password string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.data.Users {
		if u.Username == username {
			return false, nil
		}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return false, err
	}
	s.data.Users = append(s.data.Users, User{
		Username: username,
		PassHash: string(hash),
		Created:  time.Now().Unix(),
	})
	s.dirty = true
	return true, s.saveLocked()
}

func (s *Store) CheckUser(username, password string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.data.Users {
		if u.Username == username {
			return bcrypt.CompareHashAndPassword([]byte(u.PassHash), []byte(password)) == nil
		}
	}
	return false
}

// ChangePassword verifies the current password, stores the new one and rotates
// the JWT secret so existing sessions are invalidated.
func (s *Store) ChangePassword(username, current, next string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Users {
		if s.data.Users[i].Username != username {
			continue
		}
		if bcrypt.CompareHashAndPassword([]byte(s.data.Users[i].PassHash), []byte(current)) != nil {
			return false, nil
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(next), bcrypt.DefaultCost)
		if err != nil {
			return false, err
		}
		secret, err := randomB64(32)
		if err != nil {
			return false, err
		}
		s.data.Users[i].PassHash = string(hash)
		s.data.JWTSecret = secret
		s.dirty = true
		return true, s.saveLocked()
	}
	return false, nil
}

// AddMachine creates a machine and returns its plaintext token (shown once).
func (s *Store) AddMachine(name string) (Machine, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idb := make([]byte, 16)
	if _, err := rand.Read(idb); err != nil {
		return Machine{}, "", err
	}
	token, err := randomB64(32)
	if err != nil {
		return Machine{}, "", err
	}
	m := Machine{
		ID:        hex.EncodeToString(idb),
		Name:      name,
		TokenHash: hashToken(token),
		Created:   time.Now().Unix(),
	}
	s.data.Machines = append(s.data.Machines, m)
	s.dirty = true
	return m, token, s.saveLocked()
}

func (s *Store) MachineByToken(token string) (Machine, bool) {
	if token == "" {
		return Machine{}, false
	}
	h := hashToken(token)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.data.Machines {
		if m.TokenHash == h {
			return m, true
		}
	}
	return Machine{}, false
}

func (s *Store) Machine(id string) (Machine, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.data.Machines {
		if m.ID == id {
			return m, true
		}
	}
	return Machine{}, false
}

func (s *Store) Maintenance() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Maintenance
}

func (s *Store) SetMaintenance(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.Maintenance = enabled
	s.dirty = true
	return s.saveLocked()
}

func (s *Store) SetTerminalAllowed(id string, allowed bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Machines {
		if s.data.Machines[i].ID != id {
			continue
		}
		s.data.Machines[i].TerminalAllowed = allowed
		s.dirty = true
		return true, s.saveLocked()
	}
	return false, nil
}

func (s *Store) SetFileTransferAllowed(id string, allowed bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Machines {
		if s.data.Machines[i].ID != id {
			continue
		}
		s.data.Machines[i].FileTransferAllowed = allowed
		s.dirty = true
		return true, s.saveLocked()
	}
	return false, nil
}

func (s *Store) RemoveMachine(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, m := range s.data.Machines {
		if m.ID == id {
			s.data.Machines = append(s.data.Machines[:i], s.data.Machines[i+1:]...)
			s.dirty = true
			return true, s.saveLocked()
		}
	}
	return false, nil
}

// RegenerateToken replaces a machine's token and returns the new plaintext.
func (s *Store) RegenerateToken(id string) (string, bool, error) {
	token, err := randomB64(32)
	if err != nil {
		return "", false, err
	}
	h := hashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Machines {
		if s.data.Machines[i].ID == id {
			s.data.Machines[i].TokenHash = h
			s.dirty = true
			return token, true, s.saveLocked()
		}
	}
	return "", false, nil
}

// UpdateAgent records agent-reported identity and marks last_seen. It does not
// write to disk; the debounced flush persists it.
func (s *Store) UpdateAgent(id string, reg protocol.Register) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Machines {
		if s.data.Machines[i].ID != id {
			continue
		}
		m := &s.data.Machines[i]
		m.Hostname = reg.Hostname
		m.OS = reg.OS
		m.Arch = reg.Arch
		m.Version = reg.Version
		if reg.HardwareID != "" {
			m.HardwareID = reg.HardwareID
		}
		if reg.ServerURL != "" {
			m.ServerURL = reg.ServerURL
		}
		m.LastSeen = time.Now().Unix()
		s.dirty = true
		return
	}
}

func (s *Store) SetMachineServerURL(id, serverURL string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Machines {
		if s.data.Machines[i].ID != id {
			continue
		}
		s.data.Machines[i].ServerURL = serverURL
		s.dirty = true
		return true, s.saveLocked()
	}
	return false, nil
}

// SetUpdateStatus records the latest agent-reported update result without
// touching last_seen, so failures stay visible while the agent is offline.
func (s *Store) SetUpdateStatus(id string, rec protocol.UpdateRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Machines {
		if s.data.Machines[i].ID != id {
			continue
		}
		copy := rec
		s.data.Machines[i].Update = &copy
		s.dirty = true
		return s.saveLocked()
	}
	return nil
}

func (s *Store) Touch(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Machines {
		if s.data.Machines[i].ID == id {
			s.data.Machines[i].LastSeen = time.Now().Unix()
			s.dirty = true
			return
		}
	}
}

// Machines returns a copy safe to use outside the lock.
func (s *Store) Machines() []Machine {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Machine, len(s.data.Machines))
	copy(out, s.data.Machines)
	return out
}

func (s *Store) LoginAttempts() map[string]LoginAttempt {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]LoginAttempt, len(s.data.LoginAttempts))
	maps.Copy(out, s.data.LoginAttempts)
	return out
}

func (s *Store) SaveLoginAttempts(attempts map[string]LoginAttempt) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.LoginAttempts = attempts
	s.dirty = true
	return s.saveLocked()
}

// Flush persists in-memory changes if any.
func (s *Store) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	return s.saveLocked()
}

// Run flushes periodically (default 5 min) and once more when ctx is done.
func (s *Store) Run(done <-chan struct{}, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			_ = s.Flush()
		case <-done:
			_ = s.Flush()
			return
		}
	}
}

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".control-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, s.path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	s.dirty = false
	return nil
}
