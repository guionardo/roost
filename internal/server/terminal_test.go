package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/roost/internal/protocol"
)

type terminalEnv struct {
	srv      *Server
	ts       *httptest.Server
	id       string
	token    string
	agent    *websocket.Conn
	operator *http.Cookie
}

func newTerminalEnv(t *testing.T) *terminalEnv {
	t.Helper()
	srv, id, token := newWSTestEnv(t)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	agent := connectFakeAgent(t, ts, token)
	return &terminalEnv{
		srv:      srv,
		ts:       ts,
		id:       id,
		token:    token,
		agent:    agent,
		operator: sessionCookie(t, srv, "operator", RoleOperator),
	}
}

func readTermReady(t *testing.T, ws *websocket.Conn) protocol.TermReady {
	t.Helper()
	env := readWSEnv(t, ws, protocol.TypeTermReady, 2*time.Second)
	var ready protocol.TermReady
	if err := protocol.Into(env, &ready); err != nil {
		t.Fatalf("decode term_ready: %v", err)
	}
	return ready
}

func readTermData(t *testing.T, ws *websocket.Conn) protocol.TermData {
	t.Helper()
	env := readWSEnv(t, ws, protocol.TypeTermData, 2*time.Second)
	var td protocol.TermData
	if err := protocol.Into(env, &td); err != nil {
		t.Fatalf("decode term_data: %v", err)
	}
	return td
}

func writeWSEnv(t *testing.T, ws *websocket.Conn, typ, id string, v any) {
	t.Helper()
	_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := ws.WriteMessage(websocket.TextMessage, protocol.Marshal(typ, id, v)); err != nil {
		t.Fatalf("write %s: %v", typ, err)
	}
}

func terminalDialStatus(t *testing.T, ts *httptest.Server, path string, cookie *http.Cookie, header http.Header) int {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + path
	if header == nil {
		header = http.Header{}
	}
	if cookie != nil {
		header.Set("Cookie", cookie.String())
	}
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err == nil {
		_ = conn.Close()
		return http.StatusSwitchingProtocols
	}
	if resp == nil {
		t.Fatalf("dial %s failed without HTTP response: %v", path, err)
	}
	return resp.StatusCode
}

func startTerminal(t *testing.T, env *terminalEnv) (*websocket.Conn, protocol.TermReady) {
	t.Helper()
	browser := dialWS(t, env.ts, "/api/machines/"+env.id+"/terminal", env.operator, nil)
	ready := readTermReady(t, browser)
	openEnv := readWSEnv(t, env.agent, protocol.TypeTermOpen, 2*time.Second)
	var open protocol.TermOpen
	if err := protocol.Into(openEnv, &open); err != nil {
		t.Fatalf("decode term_open: %v", err)
	}
	if open.SessionID != ready.SessionID {
		t.Fatalf("term_open session %q, ready %q", open.SessionID, ready.SessionID)
	}
	return browser, ready
}

func TestTerminalInitialHandshakeAndDetailSession(t *testing.T) {
	env := newTerminalEnv(t)
	browser, ready := startTerminal(t, env)
	if ready.SessionID == "" || len(ready.ResumeToken) != 64 || ready.GraceSeconds != 120 {
		t.Fatalf("term_ready = %+v", ready)
	}

	rec := serveWithSession(env.srv, http.MethodGet, "/api/machines/"+env.id, "", env.operator)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status = %d body=%s", rec.Code, rec.Body.String())
	}
	var detail struct {
		protocol.MachineView
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if !detail.TerminalBusy || detail.TerminalSessionID != ready.SessionID {
		t.Fatalf("detail terminal busy=%v session=%q", detail.TerminalBusy, detail.TerminalSessionID)
	}

	writeWSEnv(t, env.agent, protocol.TypeTermData, ready.SessionID, protocol.TermData{SessionID: ready.SessionID, Data: []byte("hello")})
	data := readTermData(t, browser)
	if data.Offset != 0 || string(data.Data) != "hello" {
		t.Fatalf("term_data = %+v", data)
	}
	writeWSEnv(t, browser, protocol.TypeTermClose, "", struct{}{})
	readWSEnv(t, env.agent, protocol.TypeTermClose, 2*time.Second)
}

func TestTerminalDisconnectResumeReplayAndClose(t *testing.T) {
	env := newTerminalEnv(t)
	browser, ready := startTerminal(t, env)

	writeWSEnv(t, env.agent, protocol.TypeTermData, ready.SessionID, protocol.TermData{SessionID: ready.SessionID, Data: []byte("hello")})
	if got := readTermData(t, browser); string(got.Data) != "hello" || got.Offset != 0 {
		t.Fatalf("initial data = %+v", got)
	}
	_ = browser.Close()
	writeWSEnv(t, env.agent, protocol.TypeTermData, ready.SessionID, protocol.TermData{SessionID: ready.SessionID, Data: []byte("world")})
	waitHub(t, func() bool {
		env.srv.Hub.mu.RLock()
		defer env.srv.Hub.mu.RUnlock()
		tm := env.srv.Hub.terminals[ready.SessionID]
		return tm != nil && tm.attached == nil
	})
	if !env.srv.Hub.TerminalBusy(env.id) {
		t.Fatal("session should remain busy during grace")
	}

	resumePath := "/api/machines/" + env.id + "/terminal?token=" + ready.ResumeToken + "&offset=5"
	browser2 := dialWS(t, env.ts, resumePath, env.operator, nil)
	ready2 := readTermReady(t, browser2)
	if ready2.SessionID != ready.SessionID || ready2.ResumeToken != ready.ResumeToken || ready2.GraceSeconds != 120 {
		t.Fatalf("resume ready = %+v, want %+v", ready2, ready)
	}
	replay := readTermData(t, browser2)
	if replay.Offset != 5 || string(replay.Data) != "world" {
		t.Fatalf("replay = %+v", replay)
	}

	writeWSEnv(t, env.agent, protocol.TypeTermData, ready.SessionID, protocol.TermData{SessionID: ready.SessionID, Data: []byte("!")})
	live := readTermData(t, browser2)
	if live.Offset != 10 || string(live.Data) != "!" {
		t.Fatalf("live after resume = %+v", live)
	}

	writeWSEnv(t, browser2, protocol.TypeTermData, "", protocol.TermData{Data: []byte("cmd\n")})
	inputEnv := readWSEnv(t, env.agent, protocol.TypeTermData, 2*time.Second)
	var input protocol.TermData
	if err := protocol.Into(inputEnv, &input); err != nil {
		t.Fatalf("decode input: %v", err)
	}
	if input.SessionID != ready.SessionID || string(input.Data) != "cmd\n" {
		t.Fatalf("agent input = %+v", input)
	}

	writeWSEnv(t, browser2, protocol.TypeTermClose, "", struct{}{})
	closing := readWSEnv(t, env.agent, protocol.TypeTermClose, 2*time.Second)
	if closing.ID != ready.SessionID {
		t.Fatalf("term_close id = %q", closing.ID)
	}
	waitHub(t, func() bool { return !env.srv.Hub.TerminalBusy(env.id) })
	if sid := env.srv.Hub.TerminalSessionID(env.id); sid != "" {
		t.Fatalf("terminal_session_id = %q after close", sid)
	}
}

func TestTerminalResumeRejectsBadTokenAndBusy(t *testing.T) {
	env := newTerminalEnv(t)
	_, ready := startTerminal(t, env)

	if status := terminalDialStatus(t, env.ts, "/api/machines/"+env.id+"/terminal", env.operator, nil); status != http.StatusConflict {
		t.Fatalf("busy initial status = %d, want 409", status)
	}
	if status := terminalDialStatus(t, env.ts, "/api/machines/"+env.id+"/terminal?token=bad", env.operator, nil); status != http.StatusConflict {
		t.Fatalf("bad token status = %d, want 409", status)
	}

	other, otherToken, err := env.srv.Store.AddMachine("other")
	if err != nil {
		t.Fatalf("AddMachine other: %v", err)
	}
	if _, err := env.srv.Store.SetTerminalAllowed(other.ID, true); err != nil {
		t.Fatalf("SetTerminalAllowed other: %v", err)
	}
	_ = connectFakeAgent(t, env.ts, otherToken)
	if status := terminalDialStatus(t, env.ts, "/api/machines/"+other.ID+"/terminal?token="+ready.ResumeToken, env.operator, nil); status != http.StatusConflict {
		t.Fatalf("wrong machine token status = %d, want 409", status)
	}

	closeRec := serveWithSession(env.srv, http.MethodPost, "/api/machines/"+env.id+"/terminal/close", `{"token":"`+ready.ResumeToken+`"}`, env.operator)
	if closeRec.Code != http.StatusNoContent {
		t.Fatalf("close status = %d body=%s", closeRec.Code, closeRec.Body.String())
	}
	readWSEnv(t, env.agent, protocol.TypeTermClose, 2*time.Second)
	waitHub(t, func() bool { return !env.srv.Hub.TerminalBusy(env.id) })
	if status := terminalDialStatus(t, env.ts, "/api/machines/"+env.id+"/terminal?token="+ready.ResumeToken, env.operator, nil); status != http.StatusConflict {
		t.Fatalf("stale token status = %d, want 409", status)
	}
}

func TestTerminalResumeTakeoverClosesOldAttachment(t *testing.T) {
	env := newTerminalEnv(t)
	browser1, ready := startTerminal(t, env)
	resumePath := "/api/machines/" + env.id + "/terminal?token=" + ready.ResumeToken + "&offset=0"
	browser2 := dialWS(t, env.ts, resumePath, env.operator, nil)
	if got := readTermReady(t, browser2); got.SessionID != ready.SessionID {
		t.Fatalf("takeover ready = %+v", got)
	}
	_ = browser1.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err := browser1.ReadMessage()
	var closeErr *websocket.CloseError
	if !errors.As(err, &closeErr) || closeErr.Code != 4001 {
		t.Fatalf("old browser close = %v, want close code 4001", err)
	}

	writeWSEnv(t, env.agent, protocol.TypeTermData, ready.SessionID, protocol.TermData{SessionID: ready.SessionID, Data: []byte("ok")})
	if got := readTermData(t, browser2); string(got.Data) != "ok" {
		t.Fatalf("data after takeover = %+v", got)
	}
	writeWSEnv(t, browser2, protocol.TypeTermClose, "", struct{}{})
	closing := readWSEnv(t, env.agent, protocol.TypeTermClose, 2*time.Second)
	if closing.ID != ready.SessionID {
		t.Fatalf("term_close id = %q", closing.ID)
	}
	waitHub(t, func() bool { return !env.srv.Hub.TerminalBusy(env.id) })
}

func TestTerminalCloseEndpoint(t *testing.T) {
	env := newTerminalEnv(t)
	_, ready := startTerminal(t, env)

	rec := serveWithSession(env.srv, http.MethodPost, "/api/machines/"+env.id+"/terminal/close", `{"token":"wrong"}`, env.operator)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("wrong token close status = %d", rec.Code)
	}
	if !env.srv.Hub.TerminalBusy(env.id) {
		t.Fatal("wrong token must not close terminal")
	}
	rec = serveWithSession(env.srv, http.MethodPost, "/api/machines/"+env.id+"/terminal/close", `{"token":"`+ready.ResumeToken+`"}`, env.operator)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("close status = %d body=%s", rec.Code, rec.Body.String())
	}
	closing := readWSEnv(t, env.agent, protocol.TypeTermClose, 2*time.Second)
	if closing.ID != ready.SessionID {
		t.Fatalf("term_close id = %q", closing.ID)
	}
	waitHub(t, func() bool { return !env.srv.Hub.TerminalBusy(env.id) })

	rec = serveWithSession(env.srv, http.MethodPost, "/api/machines/"+env.id+"/terminal/close", `{"token":"`+ready.ResumeToken+`"}`, env.operator)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("repeated close status = %d", rec.Code)
	}
	if rec := serveWithSession(env.srv, http.MethodPost, "/api/machines/nope/terminal/close", `{"token":"x"}`, env.operator); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown machine close status = %d", rec.Code)
	}
	if rec := serveWithSession(env.srv, http.MethodPost, "/api/machines/"+env.id+"/terminal/close", `not-json`, env.operator); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON close status = %d", rec.Code)
	}
}

func TestTerminalDetachedMaintenanceTerminates(t *testing.T) {
	env := newTerminalEnv(t)
	browser, ready := startTerminal(t, env)
	_ = browser.Close()
	waitHub(t, func() bool {
		env.srv.Hub.mu.RLock()
		defer env.srv.Hub.mu.RUnlock()
		tm := env.srv.Hub.terminals[ready.SessionID]
		return tm != nil && tm.attached == nil
	})

	admin := sessionCookie(t, env.srv, "admin", RoleAdmin)
	rec := serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":true}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable maintenance = %d body=%s", rec.Code, rec.Body.String())
	}
	closing := readWSEnv(t, env.agent, protocol.TypeTermClose, 2*time.Second)
	if closing.ID != ready.SessionID {
		t.Fatalf("term_close id = %q", closing.ID)
	}
	waitHub(t, func() bool { return !env.srv.Hub.TerminalBusy(env.id) })
	serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":false}`, admin)
}

func TestTerminalAgentReconnectAndDisconnectFreeSession(t *testing.T) {
	t.Run("agent reconnect replaces stale terminal", func(t *testing.T) {
		env := newTerminalEnv(t)
		browser, ready := startTerminal(t, env)
		_ = connectFakeAgent(t, env.ts, env.token)
		exitEnv := readWSEnv(t, browser, protocol.TypeTermExit, 2*time.Second)
		var te protocol.TermExit
		if err := protocol.Into(exitEnv, &te); err != nil {
			t.Fatalf("decode term_exit: %v", err)
		}
		if te.SessionID != ready.SessionID || te.Error != "agent disconnected" {
			t.Fatalf("term_exit = %+v", te)
		}
		waitHub(t, func() bool { return !env.srv.Hub.TerminalBusy(env.id) })
	})

	t.Run("agent disconnect frees terminal", func(t *testing.T) {
		env := newTerminalEnv(t)
		browser, ready := startTerminal(t, env)
		_ = env.agent.Close()
		exitEnv := readWSEnv(t, browser, protocol.TypeTermExit, 2*time.Second)
		var te protocol.TermExit
		if err := protocol.Into(exitEnv, &te); err != nil {
			t.Fatalf("decode term_exit: %v", err)
		}
		if te.SessionID != ready.SessionID || te.Error != "agent disconnected" {
			t.Fatalf("term_exit = %+v", te)
		}
		waitHub(t, func() bool { return !env.srv.Hub.TerminalBusy(env.id) })
	})
}

func TestTerminalDetachedOwnerExpiryTerminates(t *testing.T) {
	env := newTerminalEnv(t)
	ttl := env.srv.Auth.ttl
	env.srv.Auth.ttl = time.Second
	operator := sessionCookie(t, env.srv, "operator", RoleOperator)
	env.srv.Auth.ttl = ttl

	browser := dialWS(t, env.ts, "/api/machines/"+env.id+"/terminal", operator, nil)
	ready := readTermReady(t, browser)
	readWSEnv(t, env.agent, protocol.TypeTermOpen, 2*time.Second)
	_ = browser.Close()
	waitHub(t, func() bool {
		env.srv.Hub.mu.RLock()
		defer env.srv.Hub.mu.RUnlock()
		tm := env.srv.Hub.terminals[ready.SessionID]
		return tm != nil && tm.attached == nil
	})
	closing := readWSEnv(t, env.agent, protocol.TypeTermClose, 4*time.Second)
	if closing.ID != ready.SessionID {
		t.Fatalf("term_close id = %q", closing.ID)
	}
	waitHub(t, func() bool { return !env.srv.Hub.TerminalBusy(env.id) })
}
