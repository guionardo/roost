package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/guionardo/roost/internal/protocol"
)

type fileHTTPEnv struct {
	srv      *Server
	ts       *httptest.Server
	id       string
	token    string
	agent    *websocket.Conn
	operator *http.Cookie
}

func newFileHTTPEnv(t *testing.T) *fileHTTPEnv {
	t.Helper()
	srv, id, token := newWSTestEnv(t)
	if _, err := srv.Store.SetFileTransferAllowed(id, true); err != nil {
		t.Fatalf("SetFileTransferAllowed: %v", err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	agent := connectFakeAgent(t, ts, token)
	return &fileHTTPEnv{srv: srv, ts: ts, id: id, token: token, agent: agent, operator: sessionCookie(t, srv, "operator", RoleOperator)}
}

func fileHTTPReq(t *testing.T, env *fileHTTPEnv, method, path string, body io.Reader, cookie *http.Cookie, contentLength int64) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, env.ts.URL+path, body)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if contentLength >= 0 {
		req.ContentLength = contentLength
	}
	return req
}

type httpResult struct {
	resp *http.Response
	body []byte
	err  error
}

func doHTTPAsync(req *http.Request) <-chan httpResult {
	ch := make(chan httpResult, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			ch <- httpResult{err: err}
			return
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		ch <- httpResult{resp: resp, body: body, err: readErr}
	}()
	return ch
}

func doHTTPRespAsync(req *http.Request) <-chan httpResult {
	ch := make(chan httpResult, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		ch <- httpResult{resp: resp, err: err}
	}()
	return ch
}

func waitHTTPResult(t *testing.T, ch <-chan httpResult, wait time.Duration) httpResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(wait):
		t.Fatal("timed out waiting for HTTP result")
		return httpResult{}
	}
}

func TestFileRootsHTTP(t *testing.T) {
	env := newFileHTTPEnv(t)
	if _, err := env.srv.Store.SetFileTransferAllowed(env.id, false); err != nil {
		t.Fatal(err)
	}
	ch := doHTTPAsync(fileHTTPReq(t, env, http.MethodGet, "/api/machines/"+env.id+"/files/roots", nil, env.operator, 0))
	reqEnv := readWSEnv(t, env.agent, protocol.TypeFileRootsGet, 2*time.Second)
	writeWSEnv(t, env.agent, protocol.TypeFileRootsResult, reqEnv.ID, protocol.FileRootsResult{
		Persisted: []string{"/data"}, Static: []string{"/static"}, Effective: []string{"/static", "/data"}, MaxBytes: 100,
	})
	res := waitHTTPResult(t, ch, 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusOK {
		t.Fatalf("roots get = %v err=%v body=%s", res.resp, res.err, res.body)
	}
	var roots protocol.FileRootsResult
	if err := json.Unmarshal(res.body, &roots); err != nil || len(roots.Persisted) != 1 || roots.Persisted[0] != "/data" {
		t.Fatalf("roots get body = %s err=%v", res.body, err)
	}

	put := fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/files/roots", strings.NewReader(`{"roots":["/data","/backup"]}`), env.operator, -1)
	ch = doHTTPAsync(put)
	setEnv := readWSEnv(t, env.agent, protocol.TypeFileRootsSet, 2*time.Second)
	var req protocol.FileRootsSetRequest
	if err := protocol.Into(setEnv, &req); err != nil || len(req.Roots) != 2 || req.Roots[1] != "/backup" {
		t.Fatalf("roots set request = %+v err=%v", req, err)
	}
	writeWSEnv(t, env.agent, protocol.TypeFileRootsResult, setEnv.ID, protocol.FileRootsResult{
		Persisted: []string{"/data", "/backup"}, Static: []string{"/static"}, Effective: []string{"/static", "/data", "/backup"}, MaxBytes: 100,
	})
	res = waitHTTPResult(t, ch, 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusOK || !strings.Contains(string(res.body), "/backup") {
		t.Fatalf("roots set = %v err=%v body=%s", res.resp, res.err, res.body)
	}

	bad := fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/files/roots", strings.NewReader("not-json"), env.operator, -1)
	res = waitHTTPResult(t, doHTTPAsync(bad), 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid roots JSON = %v err=%v body=%s", res.resp, res.err, res.body)
	}

	errCh := doHTTPAsync(fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/files/roots", strings.NewReader(`{"roots":["relative"]}`), env.operator, -1))
	errReq := readWSEnv(t, env.agent, protocol.TypeFileRootsSet, 2*time.Second)
	writeWSEnv(t, env.agent, protocol.TypeFileRootsResult, errReq.ID, protocol.FileRootsResult{Code: protocol.FileErrInvalid, Error: "bad root"})
	res = waitHTTPResult(t, errCh, 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(res.body), "bad root") {
		t.Fatalf("agent roots error = %v err=%v body=%s", res.resp, res.err, res.body)
	}

	offline := newFileHTTPEnv(t)
	_ = offline.agent.Close()
	waitHub(t, func() bool { return !offline.srv.Hub.IsOnline(offline.id) })
	res = waitHTTPResult(t, doHTTPAsync(fileHTTPReq(t, offline, http.MethodGet, "/api/machines/"+offline.id+"/files/roots", nil, offline.operator, 0)), 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("offline roots = %v err=%v body=%s", res.resp, res.err, res.body)
	}
}

func TestFileHTTPListAndStat(t *testing.T) {
	env := newFileHTTPEnv(t)

	list := func(path string, wantStatus int, result protocol.FileListResult) {
		t.Helper()
		q := ""
		if path != "" {
			q = "?path=" + url.QueryEscape(path)
		}
		ch := doHTTPAsync(fileHTTPReq(t, env, http.MethodGet, "/api/machines/"+env.id+"/files"+q, nil, env.operator, 0))
		reqEnv := readWSEnv(t, env.agent, protocol.TypeFileList, 2*time.Second)
		var req protocol.FileListRequest
		if err := protocol.Into(reqEnv, &req); err != nil {
			t.Fatal(err)
		}
		if req.Path != path {
			t.Fatalf("agent list path = %q, want %q", req.Path, path)
		}
		writeWSEnv(t, env.agent, protocol.TypeFileListResult, reqEnv.ID, result)
		res := waitHTTPResult(t, ch, 3*time.Second)
		if res.err != nil {
			t.Fatalf("list err: %v", res.err)
		}
		if res.resp.StatusCode != wantStatus {
			t.Fatalf("list status = %d, want %d body=%s", res.resp.StatusCode, wantStatus, res.body)
		}
		if wantStatus == http.StatusOK {
			var got protocol.FileListResult
			if err := json.Unmarshal(res.body, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Roots) != len(result.Roots) || len(got.Entries) != len(result.Entries) {
				t.Fatalf("list response = %+v, want %+v", got, result)
			}
		}
	}

	list("", http.StatusOK, protocol.FileListResult{Roots: []string{"/data"}, Separator: "/", MaxBytes: 100})
	list("/data", http.StatusOK, protocol.FileListResult{Path: "/data", Separator: "/", Entries: []protocol.FileEntry{{Name: "a", Path: "/data/a", Size: 1}}})

	statCh := doHTTPAsync(fileHTTPReq(t, env, http.MethodGet, "/api/machines/"+env.id+"/files/stat?path="+url.QueryEscape("/data/a"), nil, env.operator, 0))
	statReqEnv := readWSEnv(t, env.agent, protocol.TypeFileStat, 2*time.Second)
	writeWSEnv(t, env.agent, protocol.TypeFileStatResult, statReqEnv.ID, protocol.FileStatResult{Path: "/data/a", Name: "a", Size: 1})
	statRes := waitHTTPResult(t, statCh, 3*time.Second)
	if statRes.err != nil || statRes.resp.StatusCode != http.StatusOK {
		t.Fatalf("stat res = %+v err=%v body=%s", statRes.resp, statRes.err, statRes.body)
	}
	var stat protocol.FileStatResult
	if err := json.Unmarshal(statRes.body, &stat); err != nil || stat.Name != "a" || stat.Size != 1 {
		t.Fatalf("stat body = %s err=%v", statRes.body, err)
	}

	cases := []struct {
		code   string
		status int
	}{
		{protocol.FileErrOutsideRoots, http.StatusBadRequest},
		{protocol.FileErrInvalid, http.StatusBadRequest},
		{protocol.FileErrNotFound, http.StatusNotFound},
		{protocol.FileErrPermission, http.StatusForbidden},
		{protocol.FileErrExists, http.StatusConflict},
		{protocol.FileErrTooLarge, http.StatusRequestEntityTooLarge},
		{protocol.FileErrIO, http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			sub := newFileHTTPEnv(t)
			ch := doHTTPAsync(fileHTTPReq(t, sub, http.MethodGet, "/api/machines/"+sub.id+"/files/stat?path=/data/a", nil, sub.operator, 0))
			reqEnv := readWSEnv(t, sub.agent, protocol.TypeFileStat, 2*time.Second)
			writeWSEnv(t, sub.agent, protocol.TypeFileStatResult, reqEnv.ID, protocol.FileStatResult{Code: tc.code, Error: "boom"})
			res := waitHTTPResult(t, ch, 3*time.Second)
			if res.err != nil || res.resp.StatusCode != tc.status {
				t.Fatalf("code %s status = %v err=%v body=%s", tc.code, res.resp, res.err, res.body)
			}
			if !strings.Contains(string(res.body), tc.code) || !strings.Contains(string(res.body), "boom") {
				t.Fatalf("error body = %s", res.body)
			}
		})
	}

	t.Run("disabled and offline", func(t *testing.T) {
		sub := newFileHTTPEnv(t)
		if _, err := sub.srv.Store.SetFileTransferAllowed(sub.id, false); err != nil {
			t.Fatal(err)
		}
		res := waitHTTPResult(t, doHTTPAsync(fileHTTPReq(t, sub, http.MethodGet, "/api/machines/"+sub.id+"/files", nil, sub.operator, 0)), 3*time.Second)
		if res.err != nil || res.resp.StatusCode != http.StatusForbidden {
			t.Fatalf("disabled status = %v err=%v body=%s", res.resp, res.err, res.body)
		}

		sub2 := newFileHTTPEnv(t)
		_ = sub2.agent.Close()
		waitHub(t, func() bool { return !sub2.srv.Hub.IsOnline(sub2.id) })
		res = waitHTTPResult(t, doHTTPAsync(fileHTTPReq(t, sub2, http.MethodGet, "/api/machines/"+sub2.id+"/files", nil, sub2.operator, 0)), 3*time.Second)
		if res.err != nil || res.resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("offline status = %v err=%v body=%s", res.resp, res.err, res.body)
		}
	})
}

func TestFileHTTPDownload(t *testing.T) {
	env := newFileHTTPEnv(t)
	content := []byte("hello world")
	sum := sha256.Sum256(content)
	hexSum := hex.EncodeToString(sum[:])
	path := "/data/hello.txt"

	req := fileHTTPReq(t, env, http.MethodGet, "/api/machines/"+env.id+"/files/download?path="+url.QueryEscape(path), nil, env.operator, -1)
	respCh := doHTTPRespAsync(req)
	startEnv := readWSEnv(t, env.agent, protocol.TypeFileDownloadStart, 2*time.Second)
	var start protocol.FileDownloadStart
	if err := protocol.Into(startEnv, &start); err != nil || start.Path != path || start.ID == "" {
		t.Fatalf("download start = %+v err=%v", start, err)
	}
	writeWSEnv(t, env.agent, protocol.TypeFileDownloadMeta, start.ID, protocol.FileDownloadMeta{
		ID: start.ID, Path: path, Name: "hello.txt", SHA256: hexSum, Size: int64(len(content)), Modified: 123,
	})
	res := waitHTTPResult(t, respCh, 3*time.Second)
	if res.err != nil {
		t.Fatalf("download response: %v", res.err)
	}
	if res.resp.StatusCode != http.StatusOK || res.resp.Header.Get("Content-Length") != "11" || res.resp.Header.Get("X-Roost-SHA256") != hexSum {
		t.Fatalf("headers status=%d CL=%q sha=%q", res.resp.StatusCode, res.resp.Header.Get("Content-Length"), res.resp.Header.Get("X-Roost-SHA256"))
	}
	if cd := res.resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "hello.txt") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	writeWSEnv(t, env.agent, protocol.TypeFileDownloadChunk, start.ID, protocol.FileDownloadChunk{ID: start.ID, Seq: 1, Data: content, EOF: true})
	ackEnv := readWSEnv(t, env.agent, protocol.TypeFileAck, 2*time.Second)
	var ack protocol.FileAck
	if err := protocol.Into(ackEnv, &ack); err != nil || ack.ID != start.ID || ack.Seq != 1 {
		t.Fatalf("ack = %+v err=%v", ack, err)
	}
	body, err := io.ReadAll(res.resp.Body)
	_ = res.resp.Body.Close()
	if err != nil || !bytes.Equal(body, content) {
		t.Fatalf("download body = %q err=%v", body, err)
	}

	t.Run("checksum mismatch aborts without final chunk", func(t *testing.T) {
		sub := newFileHTTPEnv(t)
		req := fileHTTPReq(t, sub, http.MethodGet, "/api/machines/"+sub.id+"/files/download?path=/data/hello.txt", nil, sub.operator, -1)
		respCh := doHTTPRespAsync(req)
		startEnv := readWSEnv(t, sub.agent, protocol.TypeFileDownloadStart, 2*time.Second)
		var start protocol.FileDownloadStart
		_ = protocol.Into(startEnv, &start)
		writeWSEnv(t, sub.agent, protocol.TypeFileDownloadMeta, start.ID, protocol.FileDownloadMeta{
			ID: start.ID, Path: start.Path, Name: "hello.txt", SHA256: strings.Repeat("0", 64), Size: int64(len(content)),
		})
		res := waitHTTPResult(t, respCh, 3*time.Second)
		if res.err != nil {
			t.Fatalf("response err: %v", res.err)
		}
		writeWSEnv(t, sub.agent, protocol.TypeFileDownloadChunk, start.ID, protocol.FileDownloadChunk{ID: start.ID, Seq: 1, Data: content, EOF: true})
		cancelEnv := readWSEnv(t, sub.agent, protocol.TypeFileCancel, 2*time.Second)
		var cancel protocol.FileCancel
		if err := protocol.Into(cancelEnv, &cancel); err != nil || cancel.ID != start.ID {
			t.Fatalf("cancel = %+v err=%v", cancel, err)
		}
		body, readErr := io.ReadAll(res.resp.Body)
		_ = res.resp.Body.Close()
		if readErr == nil && len(body) == len(content) {
			t.Fatalf("mismatched download delivered full body: %q", body)
		}
	})

	t.Run("agent error before headers", func(t *testing.T) {
		sub := newFileHTTPEnv(t)
		ch := doHTTPAsync(fileHTTPReq(t, sub, http.MethodGet, "/api/machines/"+sub.id+"/files/download?path=/data/x", nil, sub.operator, -1))
		startEnv := readWSEnv(t, sub.agent, protocol.TypeFileDownloadStart, 2*time.Second)
		var start protocol.FileDownloadStart
		_ = protocol.Into(startEnv, &start)
		writeWSEnv(t, sub.agent, protocol.TypeFileError, start.ID, protocol.FileError{ID: start.ID, Code: protocol.FileErrNotFound, Message: "missing"})
		res := waitHTTPResult(t, ch, 3*time.Second)
		if res.err != nil || res.resp.StatusCode != http.StatusNotFound || !strings.Contains(string(res.body), "missing") {
			t.Fatalf("download error status=%v err=%v body=%s", res.resp, res.err, res.body)
		}
	})

	t.Run("client cancel sends file_cancel", func(t *testing.T) {
		sub := newFileHTTPEnv(t)
		ctx, cancel := context.WithCancel(context.Background())
		req := fileHTTPReq(t, sub, http.MethodGet, "/api/machines/"+sub.id+"/files/download?path=/data/x", nil, sub.operator, -1)
		req = req.WithContext(ctx)
		ch := doHTTPAsync(req)
		startEnv := readWSEnv(t, sub.agent, protocol.TypeFileDownloadStart, 2*time.Second)
		var start protocol.FileDownloadStart
		_ = protocol.Into(startEnv, &start)
		cancel()
		cancelEnv := readWSEnv(t, sub.agent, protocol.TypeFileCancel, 2*time.Second)
		var frame protocol.FileCancel
		if err := protocol.Into(cancelEnv, &frame); err != nil || frame.ID != start.ID {
			t.Fatalf("cancel frame = %+v err=%v", frame, err)
		}
		res := waitHTTPResult(t, ch, 3*time.Second)
		if res.err == nil && res.resp != nil && res.resp.Body != nil {
			_ = res.resp.Body.Close()
		}
	})
}

func TestFileHTTPUpload(t *testing.T) {
	uploadPath := func(env *fileHTTPEnv, dir, name string, overwrite bool, content []byte) *http.Request {
		q := url.Values{"dir": {dir}, "name": {name}, "overwrite": {map[bool]string{true: "true", false: "false"}[overwrite]}}
		req := fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/files/upload?"+q.Encode(), bytes.NewReader(content), env.operator, int64(len(content)))
		return req
	}

	t.Run("success", func(t *testing.T) {
		env := newFileHTTPEnv(t)
		content := []byte("hello world")
		sum := sha256.Sum256(content)
		hexSum := hex.EncodeToString(sum[:])
		ch := doHTTPAsync(uploadPath(env, "/data", "out.txt", true, content))
		startEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadStart, 2*time.Second)
		var start protocol.FileUploadStart
		if err := protocol.Into(startEnv, &start); err != nil {
			t.Fatal(err)
		}
		if start.Dir != "/data" || start.Name != "out.txt" || start.Size != int64(len(content)) || !start.Overwrite || start.ID == "" {
			t.Fatalf("upload start = %+v", start)
		}
		writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 0})
		chunkEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadChunk, 2*time.Second)
		var chunk protocol.FileUploadChunk
		if err := protocol.Into(chunkEnv, &chunk); err != nil || chunk.Seq != 1 || !bytes.Equal(chunk.Data, content) {
			t.Fatalf("upload chunk = %+v err=%v", chunk, err)
		}
		writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 1})
		doneEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadDone, 2*time.Second)
		var done protocol.FileUploadDone
		if err := protocol.Into(doneEnv, &done); err != nil || done.Size != int64(len(content)) {
			t.Fatalf("upload done = %+v err=%v", done, err)
		}
		writeWSEnv(t, env.agent, protocol.TypeFileUploadStaged, start.ID, protocol.FileUploadStaged{ID: start.ID, SHA256: hexSum, Size: int64(len(content))})
		commitEnv := readWSEnv(t, env.agent, protocol.TypeFileCommit, 2*time.Second)
		var commit protocol.FileCommit
		if err := protocol.Into(commitEnv, &commit); err != nil || commit.ID != start.ID {
			t.Fatalf("commit = %+v err=%v", commit, err)
		}
		writeWSEnv(t, env.agent, protocol.TypeFileDone, start.ID, protocol.FileDone{ID: start.ID, Path: "/data/out.txt", SHA256: hexSum, Size: int64(len(content))})
		res := waitHTTPResult(t, ch, 3*time.Second)
		if res.err != nil || res.resp.StatusCode != http.StatusOK {
			t.Fatalf("upload response status=%v err=%v body=%s", res.resp, res.err, res.body)
		}
		var body struct {
			Path   string `json:"path"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		}
		if err := json.Unmarshal(res.body, &body); err != nil || body.Path != "/data/out.txt" || body.Size != int64(len(content)) || body.SHA256 != hexSum {
			t.Fatalf("upload body = %s err=%v", res.body, err)
		}
	})

	t.Run("too large", func(t *testing.T) {
		env := newFileHTTPEnv(t)
		ch := doHTTPAsync(uploadPath(env, "/data", "big", false, []byte("hello")))
		startEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadStart, 2*time.Second)
		var start protocol.FileUploadStart
		_ = protocol.Into(startEnv, &start)
		writeWSEnv(t, env.agent, protocol.TypeFileError, start.ID, protocol.FileError{ID: start.ID, Code: protocol.FileErrTooLarge, Message: "too big"})
		res := waitHTTPResult(t, ch, 3*time.Second)
		if res.err != nil || res.resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(strings.ToLower(string(res.body)), "too") {
			t.Fatalf("too large status=%v err=%v body=%s", res.resp, res.err, res.body)
		}
	})

	t.Run("checksum mismatch cancels", func(t *testing.T) {
		env := newFileHTTPEnv(t)
		content := []byte("hello")
		ch := doHTTPAsync(uploadPath(env, "/data", "out.txt", false, content))
		startEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadStart, 2*time.Second)
		var start protocol.FileUploadStart
		_ = protocol.Into(startEnv, &start)
		writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 0})
		readWSEnv(t, env.agent, protocol.TypeFileUploadChunk, 2*time.Second)
		writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 1})
		readWSEnv(t, env.agent, protocol.TypeFileUploadDone, 2*time.Second)
		writeWSEnv(t, env.agent, protocol.TypeFileUploadStaged, start.ID, protocol.FileUploadStaged{ID: start.ID, SHA256: strings.Repeat("0", 64), Size: int64(len(content))})
		cancelEnv := readWSEnv(t, env.agent, protocol.TypeFileCancel, 2*time.Second)
		var cancel protocol.FileCancel
		if err := protocol.Into(cancelEnv, &cancel); err != nil || cancel.ID != start.ID {
			t.Fatalf("cancel = %+v err=%v", cancel, err)
		}
		res := waitHTTPResult(t, ch, 3*time.Second)
		if res.err != nil || res.resp.StatusCode != http.StatusBadGateway || !strings.Contains(strings.ToLower(string(res.body)), "checksum") {
			t.Fatalf("mismatch status=%v err=%v body=%s", res.resp, res.err, res.body)
		}
	})

	t.Run("invalid query", func(t *testing.T) {
		env := newFileHTTPEnv(t)
		for _, path := range []string{
			"/api/machines/" + env.id + "/files/upload?name=x",
			"/api/machines/" + env.id + "/files/upload?dir=/data",
			"/api/machines/" + env.id + "/files/upload?dir=/data&name=x&overwrite=maybe",
		} {
			res := waitHTTPResult(t, doHTTPAsync(fileHTTPReq(t, env, http.MethodPut, path, bytes.NewReader([]byte("x")), env.operator, 1)), 3*time.Second)
			if res.err != nil || res.resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("invalid query %s status=%v err=%v body=%s", path, res.resp, res.err, res.body)
			}
		}
	})
}

func TestFileHTTPCapsAndLifecycle(t *testing.T) {
	t.Run("caps", func(t *testing.T) {
		env := newFileHTTPEnv(t)
		if _, err := env.srv.files.Reserve(context.Background(), "same", env.id, "op", RoleOperator, time.Time{}); err != nil {
			t.Fatal(err)
		}
		req := fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/files/upload?dir=/data&name=x", bytes.NewReader([]byte("x")), env.operator, 1)
		res := waitHTTPResult(t, doHTTPAsync(req), 3*time.Second)
		if res.err != nil || res.resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("busy status=%v err=%v body=%s", res.resp, res.err, res.body)
		}
		env2 := newFileHTTPEnv(t)
		for i := 1; i <= maxActiveFileTransfers; i++ {
			if _, err := env2.srv.files.Reserve(context.Background(), "g"+string(rune('0'+i)), "other"+string(rune('0'+i)), "op", RoleOperator, time.Time{}); err != nil {
				t.Fatal(err)
			}
		}
		req2 := fileHTTPReq(t, env2, http.MethodPut, "/api/machines/"+env2.id+"/files/upload?dir=/data&name=x", bytes.NewReader([]byte("x")), env2.operator, 1)
		res = waitHTTPResult(t, doHTTPAsync(req2), 3*time.Second)
		if res.err != nil || res.resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("global cap status=%v err=%v body=%s", res.resp, res.err, res.body)
		}
	})

	t.Run("maintenance cancels active upload", func(t *testing.T) {
		env := newFileHTTPEnv(t)
		req := fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/files/upload?dir=/data&name=x", bytes.NewReader([]byte("hello")), env.operator, 5)
		ch := doHTTPAsync(req)
		startEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadStart, 2*time.Second)
		var start protocol.FileUploadStart
		_ = protocol.Into(startEnv, &start)
		writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 0})
		readWSEnv(t, env.agent, protocol.TypeFileUploadChunk, 2*time.Second)
		admin := sessionCookie(t, env.srv, "admin", RoleAdmin)
		rec := serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":true}`, admin)
		if rec.Code != http.StatusOK {
			t.Fatalf("maintenance = %d", rec.Code)
		}
		cancelEnv := readWSEnv(t, env.agent, protocol.TypeFileCancel, 2*time.Second)
		var cancel protocol.FileCancel
		if err := protocol.Into(cancelEnv, &cancel); err != nil || cancel.ID != start.ID {
			t.Fatalf("cancel = %+v err=%v", cancel, err)
		}
		res := waitHTTPResult(t, ch, 3*time.Second)
		if res.err != nil || res.resp.StatusCode == http.StatusOK {
			t.Fatalf("canceled upload status=%v err=%v body=%s", res.resp, res.err, res.body)
		}
		serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":false}`, admin)
	})

	t.Run("jwt expiry cancels active upload", func(t *testing.T) {
		env := newFileHTTPEnv(t)
		ttl := env.srv.Auth.ttl
		env.srv.Auth.ttl = 2 * time.Second
		operator := sessionCookie(t, env.srv, "operator", RoleOperator)
		env.srv.Auth.ttl = ttl
		req := fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/files/upload?dir=/data&name=x", bytes.NewReader([]byte("hello")), operator, 5)
		ch := doHTTPAsync(req)
		startEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadStart, 2*time.Second)
		var start protocol.FileUploadStart
		_ = protocol.Into(startEnv, &start)
		writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 0})
		readWSEnv(t, env.agent, protocol.TypeFileUploadChunk, 2*time.Second)
		cancelEnv := readWSEnv(t, env.agent, protocol.TypeFileCancel, 4*time.Second)
		var cancel protocol.FileCancel
		if err := protocol.Into(cancelEnv, &cancel); err != nil || cancel.ID != start.ID {
			t.Fatalf("cancel = %+v err=%v", cancel, err)
		}
		res := waitHTTPResult(t, ch, 3*time.Second)
		if res.err != nil || res.resp.StatusCode == http.StatusOK {
			t.Fatalf("expired upload status=%v err=%v body=%s", res.resp, res.err, res.body)
		}
	})
}

type blockingDownloadWriter struct {
	header     http.Header
	started    chan struct{}
	unblock    chan struct{}
	startOne   sync.Once
	unblockOne sync.Once
}

func newBlockingDownloadWriter() *blockingDownloadWriter {
	return &blockingDownloadWriter{
		header:  http.Header{},
		started: make(chan struct{}),
		unblock: make(chan struct{}),
	}
}

func (b *blockingDownloadWriter) Header() http.Header { return b.header }

func (b *blockingDownloadWriter) WriteHeader(int) {}

func (b *blockingDownloadWriter) Write([]byte) (int, error) {
	b.startOne.Do(func() { close(b.started) })
	select {
	case <-b.unblock:
		return 0, context.DeadlineExceeded
	case <-time.After(3 * time.Second):
		return 0, errors.New("blocked write was not interrupted")
	}
}

func (b *blockingDownloadWriter) SetWriteDeadline(t time.Time) error {
	if !t.IsZero() && !t.After(time.Now()) {
		b.unblockOne.Do(func() { close(b.unblock) })
	}
	return nil
}

func TestFileHTTPBlockedDownloadCanceled(t *testing.T) {
	env := newFileHTTPEnv(t)
	req := httptest.NewRequest(http.MethodGet, "/api/machines/"+env.id+"/files/download?path=/data/x", nil)
	req.SetPathValue("id", env.id)
	req = req.WithContext(context.WithValue(req.Context(), userKey, Session{
		Username: "operator", Name: "operator", Role: RoleOperator, ExpiresAt: time.Now().Add(time.Hour),
	}))
	bw := newBlockingDownloadWriter()
	done := make(chan struct{})
	go func() {
		env.srv.handleFileDownload(bw, req)
		close(done)
	}()
	startEnv := readWSEnv(t, env.agent, protocol.TypeFileDownloadStart, 2*time.Second)
	var start protocol.FileDownloadStart
	_ = protocol.Into(startEnv, &start)
	sum := sha256.Sum256([]byte("abc"))
	writeWSEnv(t, env.agent, protocol.TypeFileDownloadMeta, start.ID, protocol.FileDownloadMeta{
		ID: start.ID, Path: start.Path, Name: "x", SHA256: hex.EncodeToString(sum[:]), Size: 3,
	})
	writeWSEnv(t, env.agent, protocol.TypeFileDownloadChunk, start.ID, protocol.FileDownloadChunk{ID: start.ID, Seq: 1, Data: []byte("abc"), EOF: true})
	select {
	case <-bw.started:
	case <-time.After(2 * time.Second):
		t.Fatal("download write did not start")
	}
	admin := sessionCookie(t, env.srv, "admin", RoleAdmin)
	rec := serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":true}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("maintenance = %d", rec.Code)
	}
	cancelEnv := readWSEnv(t, env.agent, protocol.TypeFileCancel, 3*time.Second)
	var cancel protocol.FileCancel
	if err := protocol.Into(cancelEnv, &cancel); err != nil || cancel.ID != start.ID {
		t.Fatalf("cancel = %+v err=%v", cancel, err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("download handler did not return after cancel")
	}
	waitHub(t, func() bool { return env.srv.files.Count() == 0 })
	serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":false}`, admin)
}

func TestFileHTTPBlockedUploadCanceled(t *testing.T) {
	env := newFileHTTPEnv(t)
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	req := fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/files/upload?dir=/data&name=x", pr, env.operator, -1)
	req.ContentLength = -1
	ch := doHTTPAsync(req)
	startEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadStart, 2*time.Second)
	var start protocol.FileUploadStart
	if err := protocol.Into(startEnv, &start); err != nil {
		t.Fatal(err)
	}
	writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 0})

	admin := sessionCookie(t, env.srv, "admin", RoleAdmin)
	rec := serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":true}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("maintenance = %d", rec.Code)
	}
	cancelEnv := readWSEnv(t, env.agent, protocol.TypeFileCancel, 3*time.Second)
	var cancel protocol.FileCancel
	if err := protocol.Into(cancelEnv, &cancel); err != nil || cancel.ID != start.ID {
		t.Fatalf("cancel = %+v err=%v", cancel, err)
	}
	waitHub(t, func() bool { return env.srv.files.Count() == 0 })
	_ = pw.Close()
	res := waitHTTPResult(t, ch, 3*time.Second)
	if res.err == nil && res.resp != nil && res.resp.StatusCode == http.StatusOK {
		t.Fatalf("canceled stalled upload returned 200: %s", res.body)
	}
	serveWithSession(env.srv, http.MethodPost, "/api/maintenance", `{"enabled":false}`, admin)
}

type scriptedBody struct {
	data []byte
	err  error
}

func (r *scriptedBody) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func TestFileHTTPUploadBodyReadError(t *testing.T) {
	env := newFileHTTPEnv(t)
	req := httptest.NewRequest(http.MethodPut, "/api/machines/"+env.id+"/files/upload?dir=/data&name=x", io.NopCloser(&scriptedBody{data: []byte("hello"), err: errors.New("boom")}))
	req.SetPathValue("id", env.id)
	req = req.WithContext(context.WithValue(req.Context(), userKey, Session{
		Username: "operator", Name: "operator", Role: RoleOperator, ExpiresAt: time.Now().Add(time.Hour),
	}))
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		env.srv.handleFileUpload(rec, req)
		close(done)
	}()
	startEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadStart, 2*time.Second)
	var start protocol.FileUploadStart
	_ = protocol.Into(startEnv, &start)
	writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 0})
	readWSEnv(t, env.agent, protocol.TypeFileUploadChunk, 2*time.Second)
	writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 1})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not return on body read error")
	}
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "upload body read failed") {
		t.Fatalf("body read error response = %d %s", rec.Code, rec.Body.String())
	}
	_ = env.agent.Close()
}

func TestReserveFileTransferRechecksPolicy(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := store.AddMachine("box")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store)
	req := func(role Role) *http.Request {
		r := httptest.NewRequest(http.MethodPut, "/", nil)
		r = r.WithContext(context.WithValue(r.Context(), userKey, Session{Username: "u", Name: "u", Role: role, ExpiresAt: time.Now().Add(time.Hour)}))
		return r
	}
	stale := m
	stale.FileTransferAllowed = true
	rec := httptest.NewRecorder()
	if ctx, ok := srv.reserveFileTransfer(rec, req(RoleOperator), stale, "stale"); ok || ctx != nil {
		t.Fatal("stale allowed machine should be rejected after store disable")
	}
	if rec.Code != http.StatusForbidden || srv.files.Count() != 0 {
		t.Fatalf("stale policy = %d count=%d body=%s", rec.Code, srv.files.Count(), rec.Body.String())
	}
	if _, err := store.SetFileTransferAllowed(m.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetMaintenance(true); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	if ctx, ok := srv.reserveFileTransfer(rec, req(RoleOperator), stale, "maint-op"); ok || ctx != nil {
		t.Fatal("operator transfer reserved during maintenance")
	}
	if rec.Code != http.StatusServiceUnavailable || srv.files.Count() != 0 {
		t.Fatalf("maintenance policy = %d count=%d body=%s", rec.Code, srv.files.Count(), rec.Body.String())
	}
	rec = httptest.NewRecorder()
	ctx, ok := srv.reserveFileTransfer(rec, req(RoleAdmin), stale, "maint-admin")
	if !ok {
		t.Fatalf("admin reserve failed: %d %s", rec.Code, rec.Body.String())
	}
	if srv.files.Count() != 1 {
		t.Fatalf("admin transfer not registered")
	}
	srv.files.Release("maint-admin")
	_ = ctx
}

func TestFileAuditLogsMetadataOnly(t *testing.T) {
	old := slog.Default()
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	env := newFileHTTPEnv(t)
	content := []byte("SECRET_BODY_CONTENT")
	sum := sha256.Sum256(content)
	hexSum := hex.EncodeToString(sum[:])
	q := url.Values{"dir": {"/data"}, "name": {"out.txt"}, "overwrite": {"false"}}
	req := fileHTTPReq(t, env, http.MethodPut, "/api/machines/"+env.id+"/files/upload?"+q.Encode(), bytes.NewReader(content), env.operator, int64(len(content)))
	ch := doHTTPAsync(req)
	startEnv := readWSEnv(t, env.agent, protocol.TypeFileUploadStart, 2*time.Second)
	var start protocol.FileUploadStart
	_ = protocol.Into(startEnv, &start)
	writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 0})
	readWSEnv(t, env.agent, protocol.TypeFileUploadChunk, 2*time.Second)
	writeWSEnv(t, env.agent, protocol.TypeFileAck, start.ID, protocol.FileAck{ID: start.ID, Seq: 1})
	readWSEnv(t, env.agent, protocol.TypeFileUploadDone, 2*time.Second)
	writeWSEnv(t, env.agent, protocol.TypeFileUploadStaged, start.ID, protocol.FileUploadStaged{ID: start.ID, SHA256: hexSum, Size: int64(len(content))})
	readWSEnv(t, env.agent, protocol.TypeFileCommit, 2*time.Second)
	writeWSEnv(t, env.agent, protocol.TypeFileDone, start.ID, protocol.FileDone{ID: start.ID, Path: "/data/out.txt", SHA256: hexSum, Size: int64(len(content))})
	res := waitHTTPResult(t, ch, 3*time.Second)
	if res.err != nil || res.resp.StatusCode != http.StatusOK {
		t.Fatalf("upload status=%v err=%v body=%s", res.resp, res.err, res.body)
	}
	out := buf.String()
	for _, want := range []string{`"msg":"file transfer"`, `"direction":"upload"`, `"path":"/data/out.txt"`, `"result":"ok"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("audit log missing %s: %s", want, out)
		}
	}
	if strings.Contains(out, "SECRET_BODY_CONTENT") {
		t.Fatalf("audit log leaked content: %s", out)
	}
}
