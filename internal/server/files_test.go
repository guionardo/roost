package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

func TestStoreFileTransferAllowedDefaultAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.json")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatalf("AddMachine: %v", err)
	}
	if m.FileTransferAllowed {
		t.Fatal("new machine should default file transfer disabled")
	}
	ok, err := store.SetFileTransferAllowed(m.ID, true)
	if err != nil || !ok {
		t.Fatalf("SetFileTransferAllowed = %v, %v", ok, err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, ok := reopened.Machine(m.ID)
	if !ok || !got.FileTransferAllowed {
		t.Fatalf("persisted machine = %+v, %v", got, ok)
	}

	oldPath := filepath.Join(t.TempDir(), "old.json")
	if err := os.WriteFile(oldPath, []byte(`{"version":1,"jwt_secret":"c2VjcmV0","users":[],"machines":[{"id":"old","name":"old","token_hash":"abc","created":1}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	oldStore, err := OpenStore(oldPath)
	if err != nil {
		t.Fatalf("open old store: %v", err)
	}
	oldMachine, ok := oldStore.Machine("old")
	if !ok || oldMachine.FileTransferAllowed {
		t.Fatalf("legacy machine = %+v, %v", oldMachine, ok)
	}
}

func TestMachinePatchFileTransferAllowed(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store)

	patch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(body))
		req.SetPathValue("id", m.ID)
		rec := httptest.NewRecorder()
		srv.handleMachinePatch(rec, req)
		return rec
	}
	rec := patch(`{"file_transfer_allowed":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable file transfer = %d body=%s", rec.Code, rec.Body.String())
	}
	var view protocol.MachineView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.FileTransferAllowed {
		t.Fatalf("view = %+v", view)
	}
	if got, _ := store.Machine(m.ID); !got.FileTransferAllowed {
		t.Fatal("store not updated")
	}
	if rec := patch(`{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty patch = %d, want 400", rec.Code)
	}
	if rec := patch(`{"terminal_allowed":true}`); rec.Code != http.StatusOK {
		t.Fatalf("terminal patch = %d body=%s", rec.Code, rec.Body.String())
	}
	if got, _ := store.Machine(m.ID); !got.TerminalAllowed || !got.FileTransferAllowed {
		t.Fatalf("terminal patch changed unexpected fields: %+v", got)
	}

	ctx, err := srv.files.Reserve(context.Background(), "patch-transfer", m.ID, "operator", RoleOperator, time.Time{})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if rec := patch(`{"file_transfer_allowed":false}`); rec.Code != http.StatusOK {
		t.Fatalf("disable = %d", rec.Code)
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("disabling file transfer did not cancel active transfer")
	}
}

func TestFileRegistryCapsAndCancel(t *testing.T) {
	r := newFileRegistry()
	for i := 1; i <= maxActiveFileTransfers; i++ {
		mid := "m" + string(rune('0'+i))
		if _, err := r.Reserve(context.Background(), "t"+string(rune('0'+i)), mid, "op", RoleOperator, time.Time{}); err != nil {
			t.Fatalf("reserve %d: %v", i, err)
		}
	}
	if _, err := r.Reserve(context.Background(), "tm1b", "m1", "op", RoleOperator, time.Time{}); !errors.Is(err, ErrFileTransferBusy) {
		t.Fatalf("same machine err = %v", err)
	}
	if _, err := r.Reserve(context.Background(), "t5", "m5", "op", RoleOperator, time.Time{}); !errors.Is(err, ErrTooManyFileTransfers) {
		t.Fatalf("global cap err = %v", err)
	}
	if r.Count() != maxActiveFileTransfers {
		t.Fatalf("count = %d", r.Count())
	}
	r.Release("t1")
	if r.Count() != maxActiveFileTransfers-1 {
		t.Fatalf("count after release = %d", r.Count())
	}

	r2 := newFileRegistry()
	op1, _ := r2.Reserve(context.Background(), "op1", "m1", "op", RoleOperator, time.Time{})
	op2, _ := r2.Reserve(context.Background(), "op2", "m2", "op", RoleOperator, time.Time{})
	adminCtx, _ := r2.Reserve(context.Background(), "ad1", "m3", "admin", RoleAdmin, time.Time{})
	r2.CancelNonAdmin()
	for _, ctx := range []context.Context{op1, op2} {
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("operator transfer not canceled by maintenance")
		}
	}
	if adminCtx.Err() != nil {
		t.Fatal("admin transfer should not be canceled by CancelNonAdmin")
	}
	r2.CancelMachine("m3")
	select {
	case <-adminCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("CancelMachine did not cancel")
	}
	r2.Release("ad1")
	r2.Release("ad1")
}

func TestHubSendWaitAndFileChannels(t *testing.T) {
	h := NewHub(4)
	ac := &agentConn{send: make(chan []byte, 1), done: make(chan struct{})}
	h.mu.Lock()
	h.agents["m1"] = ac
	h.mu.Unlock()

	if err := h.SendWait(context.Background(), "m1", []byte("one")); err != nil {
		t.Fatalf("SendWait: %v", err)
	}
	if got := <-ac.send; string(got) != "one" {
		t.Fatalf("sent = %q", got)
	}
	if err := h.SendWait(context.Background(), "missing", []byte("x")); !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("offline err = %v", err)
	}
	ac.send <- []byte("fill")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := h.SendWait(ctx, "m1", []byte("blocked")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked SendWait err = %v", err)
	}
	<-ac.send
	close(ac.done)
	if err := h.SendWait(context.Background(), "m1", []byte("closed")); !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("closed agent err = %v", err)
	}

	ch := h.RegisterFileChannel("t1")
	env, err := protocol.Decode(protocol.Marshal(protocol.TypeFileListResult, "t1", protocol.FileListResult{Path: "/r"}))
	if err != nil {
		t.Fatal(err)
	}
	h.deliverFileEnvelope(env)
	select {
	case got := <-ch:
		if got.Type != protocol.TypeFileListResult {
			t.Fatalf("type = %q", got.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("file envelope not delivered")
	}
	unknown, _ := protocol.Decode(protocol.Marshal(protocol.TypeFileError, "missing", protocol.FileError{}))
	h.deliverFileEnvelope(unknown)
	h.UnregisterFileChannel("t1")
	h.deliverFileEnvelope(env)
	select {
	case got := <-ch:
		t.Fatalf("delivered after unregister: %+v", got)
	default:
	}

	// RequestFileList/RequestFileStat with a fake responder.
	ac2 := &agentConn{send: make(chan []byte, 8), done: make(chan struct{})}
	h.mu.Lock()
	h.agents["m2"] = ac2
	h.mu.Unlock()
	go func() {
		for msg := range ac2.send {
			reqEnv, err := protocol.Decode(msg)
			if err != nil {
				continue
			}
			var out any
			switch reqEnv.Type {
			case protocol.TypeFileList:
				var req protocol.FileListRequest
				_ = protocol.Into(reqEnv, &req)
				out = protocol.FileListResult{Path: req.Path, Roots: []string{"/r"}, Separator: "/", MaxBytes: 100}
			case protocol.TypeFileStat:
				var req protocol.FileStatRequest
				_ = protocol.Into(reqEnv, &req)
				out = protocol.FileStatResult{Path: req.Path, Name: "a.txt", Size: 3}
			default:
				continue
			}
			resp, _ := protocol.Decode(protocol.Marshal(reqEnv.Type+"_result", reqEnv.ID, out))
			h.deliverFileEnvelope(resp)
		}
	}()
	list, err := h.RequestFileList(context.Background(), "m2", "", time.Second)
	if err != nil || len(list.Roots) != 1 || list.MaxBytes != 100 {
		t.Fatalf("list = %+v, err=%v", list, err)
	}
	st, err := h.RequestFileStat(context.Background(), "m2", "/r/a.txt", time.Second)
	if err != nil || st.Name != "a.txt" || st.Size != 3 {
		t.Fatalf("stat = %+v, err=%v", st, err)
	}
	if _, err := h.RequestFileList(context.Background(), "missing", "", 50*time.Millisecond); !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("offline request err = %v", err)
	}
	// No responder on m3: timeout.
	ac3 := &agentConn{send: make(chan []byte, 4), done: make(chan struct{})}
	h.mu.Lock()
	h.agents["m3"] = ac3
	h.mu.Unlock()
	if _, err := h.RequestFileList(context.Background(), "m3", "", 40*time.Millisecond); err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestHubAgentResetCallback(t *testing.T) {
	srv, id, token := newWSTestEnv(t)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	_ = connectFakeAgent(t, ts, token)
	ctx1, err := srv.files.Reserve(context.Background(), "t-replace", id, "op", RoleOperator, time.Time{})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	agent2 := connectFakeAgent(t, ts, token)
	select {
	case <-ctx1.Done():
	case <-time.After(time.Second):
		t.Fatal("agent replacement did not cancel transfer")
	}
	ctx2, err := srv.files.Reserve(context.Background(), "t-disconnect", id, "op", RoleOperator, time.Time{})
	if err != nil {
		t.Fatalf("reserve2: %v", err)
	}
	_ = agent2.Close()
	select {
	case <-ctx2.Done():
	case <-time.After(time.Second):
		t.Fatal("agent disconnect did not cancel transfer")
	}
}

func TestMaintenanceCancelsNonAdminFileTransfers(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store)
	operatorCtx, err := srv.files.Reserve(context.Background(), "maint-op", "m1", "op", RoleOperator, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	adminCtx, err := srv.files.Reserve(context.Background(), "maint-admin", "m2", "admin", RoleAdmin, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	admin := sessionCookie(t, srv, "admin", RoleAdmin)
	rec := serveWithSession(srv, http.MethodPost, "/api/maintenance", `{"enabled":true}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("maintenance status = %d body=%s", rec.Code, rec.Body.String())
	}
	select {
	case <-operatorCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("operator transfer not canceled")
	}
	if adminCtx.Err() != nil {
		t.Fatal("admin transfer canceled")
	}
	serveWithSession(srv, http.MethodPost, "/api/maintenance", `{"enabled":false}`, admin)
}
