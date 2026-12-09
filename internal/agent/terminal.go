package agent

import (
	"sync"

	"github.com/guionardo/roost/internal/protocol"
)

type termManager struct {
	mu       sync.Mutex
	sessions map[string]*termSession
	send     func(typ, id string, v any) error
}

type termSession struct {
	p    *ptyProcess
	once sync.Once
}

func newTermManager(send func(typ, id string, v any) error) *termManager {
	return &termManager{sessions: map[string]*termSession{}, send: send}
}

func (m *termManager) Open(sessionID string, cols, rows uint16) {
	p, err := startPTY(cols, rows)
	if err != nil {
		_ = m.send(protocol.TypeTermExit, sessionID, protocol.TermExit{SessionID: sessionID, Code: -1, Error: err.Error()})
		return
	}
	s := &termSession{p: p}
	m.mu.Lock()
	m.sessions[sessionID] = s
	m.mu.Unlock()
	go m.pump(sessionID, s)
}

func (m *termManager) pump(sessionID string, s *termSession) {
	buf := make([]byte, 32*1024)
	for {
		n, err := s.p.Read(buf)
		if n > 0 {
			data := make([]byte, n)
			copy(data, buf[:n])
			_ = m.send(protocol.TypeTermData, sessionID, protocol.TermData{SessionID: sessionID, Data: data})
		}
		if err != nil {
			break
		}
	}
	code := s.p.Wait()
	m.remove(sessionID)
	_ = m.send(protocol.TypeTermExit, sessionID, protocol.TermExit{SessionID: sessionID, Code: code})
}

func (m *termManager) Write(sessionID string, data []byte) {
	if s := m.get(sessionID); s != nil {
		_, _ = s.p.Write(data)
	}
}

func (m *termManager) Resize(sessionID string, cols, rows uint16) {
	if s := m.get(sessionID); s != nil {
		_ = s.p.Resize(cols, rows)
	}
}

func (m *termManager) Close(sessionID string) {
	if s := m.remove(sessionID); s != nil {
		s.once.Do(func() { s.p.Close() })
	}
}

func (m *termManager) CloseAll() {
	m.mu.Lock()
	sessions := m.sessions
	m.sessions = map[string]*termSession{}
	m.mu.Unlock()
	for _, s := range sessions {
		s.once.Do(func() { s.p.Close() })
	}
}

func (m *termManager) get(sessionID string) *termSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[sessionID]
}

func (m *termManager) remove(sessionID string) *termSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[sessionID]
	delete(m.sessions, sessionID)
	return s
}
