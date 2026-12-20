package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/guionardo/roost/internal/protocol"
)

type frameRecorder struct {
	mu     sync.Mutex
	frames chan protocol.Envelope
}

func newFrameRecorder() *frameRecorder {
	return &frameRecorder{frames: make(chan protocol.Envelope, 128)}
}

func (r *frameRecorder) write(typ, id string, v any) error {
	raw := protocol.Marshal(typ, id, v)
	env, err := protocol.Decode(raw)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case r.frames <- env:
	default:
	}
	return nil
}

func (r *frameRecorder) next(t *testing.T, wantType string) protocol.Envelope {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case env := <-r.frames:
			if env.Type != wantType {
				t.Fatalf("frame type = %q, want %q; data=%s", env.Type, wantType, env.Data)
			}
			return env
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", wantType)
		}
	}
}

func (r *frameRecorder) expectNoFrame(t *testing.T, wait time.Duration) {
	t.Helper()
	select {
	case env := <-r.frames:
		t.Fatalf("unexpected frame %s data=%s", env.Type, env.Data)
	case <-time.After(wait):
	}
}

func makeEnvelope(t *testing.T, typ, id string, v any) protocol.Envelope {
	t.Helper()
	env, err := protocol.Decode(protocol.Marshal(typ, id, v))
	if err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	return env
}

func decodeFrame[T any](t *testing.T, env protocol.Envelope) T {
	t.Helper()
	var out T
	if err := protocol.Into(env, &out); err != nil {
		t.Fatalf("decode %s: %v", env.Type, err)
	}
	return out
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met")
}

func shaHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func noUploadTemps(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".roost-upload-") {
			t.Fatalf("leftover temp file %q", e.Name())
		}
	}
}

func TestParseTransferMaxBytesAndRoots(t *testing.T) {
	for _, in := range []string{"1", "1024"} {
		got, err := ParseTransferMaxBytes(in)
		if err != nil || got <= 0 {
			t.Errorf("ParseTransferMaxBytes(%q) = %d, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0", "-1", "bad", "1.5"} {
		if got, err := ParseTransferMaxBytes(in); err == nil {
			t.Errorf("ParseTransferMaxBytes(%q) = %d, want error", in, got)
		}
	}
	dir := t.TempDir()
	a := filepath.Join(dir, "a", "..")
	roots := NormalizeTransferRoots([]string{"", "  ", dir, a, dir})
	if len(roots) != 1 || roots[0] != dir {
		t.Fatalf("roots = %v, want [%s]", roots, dir)
	}
	if got := NormalizeTransferRoots(nil); len(got) != 0 {
		t.Fatalf("empty roots = %v", got)
	}
}

func TestFileListRootsAndDirectory(t *testing.T) {
	root := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(root, "escape.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	rec := newFrameRecorder()
	mgr := newFileManager([]string{root}, 1234, rec.write)
	defer mgr.CloseAll()

	mgr.HandleList(makeEnvelope(t, protocol.TypeFileList, "list-roots", protocol.FileListRequest{}))
	rootsRes := decodeFrame[protocol.FileListResult](t, rec.next(t, protocol.TypeFileListResult))
	if len(rootsRes.Roots) != 1 || rootsRes.Roots[0] != root || rootsRes.MaxBytes != 1234 || rootsRes.Separator != string(filepath.Separator) {
		t.Fatalf("roots result = %+v", rootsRes)
	}

	mgr.HandleList(makeEnvelope(t, protocol.TypeFileList, "list-root", protocol.FileListRequest{Path: root}))
	rootRes := decodeFrame[protocol.FileListResult](t, rec.next(t, protocol.TypeFileListResult))
	if rootRes.Code != "" || rootRes.Error != "" || len(rootRes.Entries) != 3 {
		t.Fatalf("root list = %+v", rootRes)
	}
	if rootRes.Entries[0].Name != "sub" || !rootRes.Entries[0].IsDir {
		t.Fatalf("dirs should sort first: %+v", rootRes.Entries)
	}
	var foundA, foundLink bool
	for _, e := range rootRes.Entries {
		switch e.Name {
		case "a.txt":
			foundA = e.Path == filepath.Join(root, "a.txt") && e.Size == 5 && !e.IsDir
		case "escape.txt":
			foundLink = e.IsSymlink && e.Path == filepath.Join(root, "escape.txt")
		}
	}
	if !foundA || !foundLink {
		t.Fatalf("entries missing expected metadata: %+v", rootRes.Entries)
	}

	mgr.HandleList(makeEnvelope(t, protocol.TypeFileList, "list-sub", protocol.FileListRequest{Path: filepath.Join(root, "sub")}))
	subRes := decodeFrame[protocol.FileListResult](t, rec.next(t, protocol.TypeFileListResult))
	if subRes.Parent != root || len(subRes.Entries) != 0 {
		t.Fatalf("sub list = %+v", subRes)
	}

	mgr.HandleStat(makeEnvelope(t, protocol.TypeFileStat, "stat-file", protocol.FileStatRequest{Path: filepath.Join(root, "a.txt")}))
	stat := decodeFrame[protocol.FileStatResult](t, rec.next(t, protocol.TypeFileStatResult))
	if stat.Name != "a.txt" || stat.Size != 5 || stat.IsDir || stat.Code != "" {
		t.Fatalf("stat = %+v", stat)
	}

	mgr.HandleList(makeEnvelope(t, protocol.TypeFileList, "missing", protocol.FileListRequest{Path: filepath.Join(root, "nope")}))
	missing := decodeFrame[protocol.FileListResult](t, rec.next(t, protocol.TypeFileListResult))
	if missing.Code != protocol.FileErrNotFound {
		t.Fatalf("missing code = %q", missing.Code)
	}
	for _, p := range []string{filepath.Join(root, "..", "x"), outsideFile} {
		mgr.HandleStat(makeEnvelope(t, protocol.TypeFileStat, "outside", protocol.FileStatRequest{Path: p}))
		res := decodeFrame[protocol.FileStatResult](t, rec.next(t, protocol.TypeFileStatResult))
		if res.Code != protocol.FileErrOutsideRoots {
			t.Fatalf("outside stat %q code = %q", p, res.Code)
		}
	}

	rec2 := newFrameRecorder()
	mgr2 := newFileManager([]string{root}, 100, rec2.write)
	defer mgr2.CloseAll()
	mgr2.StartDownload(makeEnvelope(t, protocol.TypeFileDownloadStart, "dl-escape", protocol.FileDownloadStart{ID: "dl-escape", Path: filepath.Join(root, "escape.txt")}))
	errRes := decodeFrame[protocol.FileError](t, rec2.next(t, protocol.TypeFileError))
	if errRes.Code != protocol.FileErrOutsideRoots {
		t.Fatalf("symlink download code = %q", errRes.Code)
	}
}

func TestFileUploadCommitChecksumAndAtomicNoClobber(t *testing.T) {
	root := t.TempDir()
	content := []byte("hello world")
	rec := newFrameRecorder()
	mgr := newFileManager([]string{root}, 100, rec.write)
	defer mgr.CloseAll()

	startUpload := func(id, name string, size int64, overwrite bool) {
		mgr.StartUpload(makeEnvelope(t, protocol.TypeFileUploadStart, id, protocol.FileUploadStart{ID: id, Dir: root, Name: name, Size: size, Overwrite: overwrite}))
	}
	sendChunk := func(id string, seq uint64, data []byte) {
		mgr.Dispatch(makeEnvelope(t, protocol.TypeFileUploadChunk, id, protocol.FileUploadChunk{ID: id, Seq: seq, Data: data}))
	}
	sendDone := func(id string, size int64) {
		mgr.Dispatch(makeEnvelope(t, protocol.TypeFileUploadDone, id, protocol.FileUploadDone{ID: id, Size: size}))
	}
	sendCommit := func(id string) {
		mgr.Dispatch(makeEnvelope(t, protocol.TypeFileCommit, id, protocol.FileCommit{ID: id}))
	}
	sendCancel := func(id string) {
		mgr.Dispatch(makeEnvelope(t, protocol.TypeFileCancel, id, protocol.FileCancel{ID: id}))
	}

	startUpload("up1", "out.bin", int64(len(content)), false)
	ack := decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	if ack.ID != "up1" || ack.Seq != 0 {
		t.Fatalf("ready ack = %+v", ack)
	}
	sendChunk("up1", 1, content[:6])
	if ack = decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck)); ack.Seq != 1 {
		t.Fatalf("chunk1 ack = %+v", ack)
	}
	sendChunk("up1", 2, content[6:])
	if ack = decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck)); ack.Seq != 2 {
		t.Fatalf("chunk2 ack = %+v", ack)
	}
	sendDone("up1", int64(len(content)))
	staged := decodeFrame[protocol.FileUploadStaged](t, rec.next(t, protocol.TypeFileUploadStaged))
	if staged.SHA256 != shaHex(content) || staged.Size != int64(len(content)) {
		t.Fatalf("staged = %+v", staged)
	}
	if _, err := os.Stat(filepath.Join(root, "out.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination should not exist before commit: %v", err)
	}
	sendCommit("up1")
	done := decodeFrame[protocol.FileDone](t, rec.next(t, protocol.TypeFileDone))
	if done.Path != filepath.Join(root, "out.bin") || done.SHA256 != shaHex(content) || done.Size != int64(len(content)) {
		t.Fatalf("done = %+v", done)
	}
	got, err := os.ReadFile(filepath.Join(root, "out.bin"))
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("committed content = %q err=%v", got, err)
	}
	noUploadTemps(t, root)

	// overwrite=false existing destination fails without changing it
	if err := os.WriteFile(filepath.Join(root, "exists.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	startUpload("up2", "exists.txt", 3, false)
	errRes := decodeFrame[protocol.FileError](t, rec.next(t, protocol.TypeFileError))
	if errRes.Code != protocol.FileErrExists {
		t.Fatalf("exists code = %q", errRes.Code)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "exists.txt")); string(got) != "keep" {
		t.Fatalf("existing destination changed: %q", got)
	}

	// overwrite=true replaces atomically at commit
	startUpload("up3", "exists.txt", 3, true)
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	sendChunk("up3", 1, []byte("new"))
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	sendDone("up3", 3)
	decodeFrame[protocol.FileUploadStaged](t, rec.next(t, protocol.TypeFileUploadStaged))
	sendCommit("up3")
	decodeFrame[protocol.FileDone](t, rec.next(t, protocol.TypeFileDone))
	if got, _ := os.ReadFile(filepath.Join(root, "exists.txt")); string(got) != "new" {
		t.Fatalf("overwrite content = %q", got)
	}

	// destination appears between start and commit: overwrite=false must not clobber.
	startUpload("up4", "race.txt", 5, false)
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	if err := os.WriteFile(filepath.Join(root, "race.txt"), []byte("winner"), 0o600); err != nil {
		t.Fatal(err)
	}
	sendChunk("up4", 1, []byte("loser"))
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	sendDone("up4", 5)
	decodeFrame[protocol.FileUploadStaged](t, rec.next(t, protocol.TypeFileUploadStaged))
	sendCommit("up4")
	errRes = decodeFrame[protocol.FileError](t, rec.next(t, protocol.TypeFileError))
	if errRes.Code != protocol.FileErrExists {
		t.Fatalf("race code = %q", errRes.Code)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "race.txt")); string(got) != "winner" {
		t.Fatalf("race destination changed: %q", got)
	}
	noUploadTemps(t, root)

	// declared oversize -> too_large
	smallRec := newFrameRecorder()
	small := newFileManager([]string{root}, 4, smallRec.write)
	defer small.CloseAll()
	small.StartUpload(makeEnvelope(t, protocol.TypeFileUploadStart, "big1", protocol.FileUploadStart{ID: "big1", Dir: root, Name: "big.bin", Size: 10}))
	errRes = decodeFrame[protocol.FileError](t, smallRec.next(t, protocol.TypeFileError))
	if errRes.Code != protocol.FileErrTooLarge {
		t.Fatalf("declared oversize code = %q", errRes.Code)
	}
	small.StartUpload(makeEnvelope(t, protocol.TypeFileUploadStart, "big2", protocol.FileUploadStart{ID: "big2", Dir: root, Name: "big2.bin", Size: -1}))
	decodeFrame[protocol.FileAck](t, smallRec.next(t, protocol.TypeFileAck))
	small.Dispatch(makeEnvelope(t, protocol.TypeFileUploadChunk, "big2", protocol.FileUploadChunk{ID: "big2", Seq: 1, Data: []byte("12345")}))
	errRes = decodeFrame[protocol.FileError](t, smallRec.next(t, protocol.TypeFileError))
	if errRes.Code != protocol.FileErrTooLarge {
		t.Fatalf("stream oversize code = %q", errRes.Code)
	}
	noUploadTemps(t, root)

	// cancel removes temp and does not create destination
	startUpload("up5", "cancel.bin", -1, false)
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	sendChunk("up5", 1, []byte("part"))
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	sendCancel("up5")
	waitFor(t, func() bool {
		_, err := os.Stat(filepath.Join(root, "cancel.bin"))
		return errors.Is(err, os.ErrNotExist)
	})
	time.Sleep(30 * time.Millisecond)
	noUploadTemps(t, root)

	// CloseAll cancels in-flight upload and cleans temp
	startUpload("up6", "closing.bin", -1, false)
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	sendChunk("up6", 1, []byte("part"))
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	mgr.CloseAll()
	waitFor(t, func() bool {
		entries, err := os.ReadDir(root)
		if err != nil {
			return false
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".roost-upload-") {
				return false
			}
		}
		return true
	})

	for _, name := range []string{"../x", "a/b", `a\b`, ".", "..", "", "a\x00b"} {
		rec2 := newFrameRecorder()
		m := newFileManager([]string{root}, 100, rec2.write)
		m.StartUpload(makeEnvelope(t, protocol.TypeFileUploadStart, "bad", protocol.FileUploadStart{ID: "bad", Dir: root, Name: name}))
		errRes = decodeFrame[protocol.FileError](t, rec2.next(t, protocol.TypeFileError))
		if errRes.Code != protocol.FileErrInvalid {
			t.Fatalf("invalid name %q code = %q", name, errRes.Code)
		}
		m.CloseAll()
	}
}

func TestFileDownloadFlowAndCancel(t *testing.T) {
	root := t.TempDir()
	content := []byte("hello world")
	file := filepath.Join(root, "a.txt")
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := newFrameRecorder()
	mgr := newFileManager([]string{root}, 1<<20, rec.write)
	defer mgr.CloseAll()

	mgr.StartDownload(makeEnvelope(t, protocol.TypeFileDownloadStart, "dl1", protocol.FileDownloadStart{ID: "dl1", Path: file}))
	meta := decodeFrame[protocol.FileDownloadMeta](t, rec.next(t, protocol.TypeFileDownloadMeta))
	if meta.ID != "dl1" || meta.Name != "a.txt" || meta.Size != int64(len(content)) || meta.SHA256 != shaHex(content) {
		t.Fatalf("meta = %+v", meta)
	}
	chunk := decodeFrame[protocol.FileDownloadChunk](t, rec.next(t, protocol.TypeFileDownloadChunk))
	if chunk.Seq != 1 || !chunk.EOF || string(chunk.Data) != string(content) {
		t.Fatalf("chunk = %+v", chunk)
	}
	mgr.Dispatch(makeEnvelope(t, protocol.TypeFileAck, "dl1", protocol.FileAck{ID: "dl1", Seq: 1}))
	rec.expectNoFrame(t, 50*time.Millisecond)

	// multi-chunk and zero-byte files
	large := bytes.Repeat([]byte("x"), transferChunkSize*2+17)
	if err := os.WriteFile(filepath.Join(root, "large.bin"), large, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr.StartDownload(makeEnvelope(t, protocol.TypeFileDownloadStart, "dl2", protocol.FileDownloadStart{ID: "dl2", Path: filepath.Join(root, "large.bin")}))
	meta = decodeFrame[protocol.FileDownloadMeta](t, rec.next(t, protocol.TypeFileDownloadMeta))
	if meta.Size != int64(len(large)) || meta.SHA256 != shaHex(large) {
		t.Fatalf("large meta = %+v", meta)
	}
	var seqs []uint64
	for {
		chunk = decodeFrame[protocol.FileDownloadChunk](t, rec.next(t, protocol.TypeFileDownloadChunk))
		seqs = append(seqs, chunk.Seq)
		mgr.Dispatch(makeEnvelope(t, protocol.TypeFileAck, "dl2", protocol.FileAck{ID: "dl2", Seq: chunk.Seq}))
		if chunk.EOF {
			break
		}
	}
	if !slices.Equal(seqs, []uint64{1, 2, 3}) {
		t.Fatalf("seqs = %v", seqs)
	}

	if err := os.WriteFile(filepath.Join(root, "empty"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr.StartDownload(makeEnvelope(t, protocol.TypeFileDownloadStart, "dl3", protocol.FileDownloadStart{ID: "dl3", Path: filepath.Join(root, "empty")}))
	meta = decodeFrame[protocol.FileDownloadMeta](t, rec.next(t, protocol.TypeFileDownloadMeta))
	if meta.Size != 0 || meta.SHA256 != shaHex(nil) {
		t.Fatalf("empty meta = %+v", meta)
	}
	chunk = decodeFrame[protocol.FileDownloadChunk](t, rec.next(t, protocol.TypeFileDownloadChunk))
	if chunk.Seq != 1 || !chunk.EOF || len(chunk.Data) != 0 {
		t.Fatalf("empty chunk = %+v", chunk)
	}
	mgr.Dispatch(makeEnvelope(t, protocol.TypeFileAck, "dl3", protocol.FileAck{ID: "dl3", Seq: 1}))

	// cancel stops download without error/done
	mgr.StartDownload(makeEnvelope(t, protocol.TypeFileDownloadStart, "dl4", protocol.FileDownloadStart{ID: "dl4", Path: filepath.Join(root, "large.bin")}))
	decodeFrame[protocol.FileDownloadMeta](t, rec.next(t, protocol.TypeFileDownloadMeta))
	decodeFrame[protocol.FileDownloadChunk](t, rec.next(t, protocol.TypeFileDownloadChunk))
	mgr.Dispatch(makeEnvelope(t, protocol.TypeFileCancel, "dl4", protocol.FileCancel{ID: "dl4"}))
	rec.expectNoFrame(t, 50*time.Millisecond)

	// error cases
	smallRec := newFrameRecorder()
	small := newFileManager([]string{root}, 4, smallRec.write)
	defer small.CloseAll()
	small.StartDownload(makeEnvelope(t, protocol.TypeFileDownloadStart, "dl-big", protocol.FileDownloadStart{ID: "dl-big", Path: file}))
	errRes := decodeFrame[protocol.FileError](t, smallRec.next(t, protocol.TypeFileError))
	if errRes.Code != protocol.FileErrTooLarge {
		t.Fatalf("oversize download code = %q", errRes.Code)
	}
	small.StartDownload(makeEnvelope(t, protocol.TypeFileDownloadStart, "dl-dir", protocol.FileDownloadStart{ID: "dl-dir", Path: root}))
	errRes = decodeFrame[protocol.FileError](t, smallRec.next(t, protocol.TypeFileError))
	if errRes.Code != protocol.FileErrInvalid {
		t.Fatalf("dir download code = %q", errRes.Code)
	}
}

func TestFileListStatHandlersAndDispatch(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := newFrameRecorder()
	mgr := newFileManager([]string{root}, 100, rec.write)
	defer mgr.CloseAll()

	mgr.HandleList(makeEnvelope(t, protocol.TypeFileList, "req-list", protocol.FileListRequest{Path: root}))
	listEnv := rec.next(t, protocol.TypeFileListResult)
	if listEnv.ID != "req-list" {
		t.Fatalf("list id = %q", listEnv.ID)
	}
	mgr.HandleStat(makeEnvelope(t, protocol.TypeFileStat, "req-stat", protocol.FileStatRequest{Path: filepath.Join(root, "a")}))
	statEnv := rec.next(t, protocol.TypeFileStatResult)
	if statEnv.ID != "req-stat" {
		t.Fatalf("stat id = %q", statEnv.ID)
	}
	badEnv := protocol.Envelope{Type: protocol.TypeFileList, ID: "bad", Data: []byte("not-json")}
	mgr.HandleList(badEnv)
	bad := decodeFrame[protocol.FileListResult](t, rec.next(t, protocol.TypeFileListResult))
	if bad.Code != protocol.FileErrInvalid {
		t.Fatalf("malformed list code = %q", bad.Code)
	}
	mgr.Dispatch(makeEnvelope(t, protocol.TypeFileCancel, "unknown", protocol.FileCancel{ID: "unknown"}))
	mgr.CloseAll()
	mgr.CloseAll()
}

func TestTransferRootsFileAndCLI(t *testing.T) {
	base := t.TempDir()
	logFile := filepath.Join(base, "agent.log")
	rootsFile := DefaultTransferRootsPath(logFile)
	if rootsFile != filepath.Join(base, "transfer-roots.json") {
		t.Fatalf("default roots path = %q", rootsFile)
	}
	r1, r2 := filepath.Join(base, "r1"), filepath.Join(base, "r2")
	for _, d := range []string{r1, r2} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		full := append([]string{"-log-file", logFile}, args...)
		code := RunTransferRootsCLI(full, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}
	code, out, _ := run("list")
	if code != 0 || !strings.Contains(out, "(none)") {
		t.Fatalf("empty list code=%d out=%q", code, out)
	}
	if code, out, errOut := run("add", r1); code != 0 || !strings.Contains(out, r1) {
		t.Fatalf("add r1 code=%d out=%q err=%q", code, out, errOut)
	}
	info, err := os.Stat(rootsFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("roots file stat = %v err=%v", info, err)
	}
	if code, _, _ := run("add", r1); code != 0 {
		t.Fatalf("duplicate add code = %d", code)
	}
	if roots, err := LoadTransferRootsFile(rootsFile); err != nil || len(roots) != 1 || roots[0] != r1 {
		t.Fatalf("roots after duplicate add = %v err=%v", roots, err)
	}
	if code, _, _ := run("add", r2); code != 0 {
		t.Fatal("add r2 failed")
	}
	code, out, _ = run("list")
	if code != 0 || !strings.Contains(out, r1) || !strings.Contains(out, r2) {
		t.Fatalf("list = code %d out %q", code, out)
	}
	if code, _, _ := run("remove", r1); code != 0 {
		t.Fatal("remove r1 failed")
	}
	code, out, _ = run("list")
	if code != 0 || strings.Contains(out, r1) || !strings.Contains(out, r2) {
		t.Fatalf("list after remove = %q", out)
	}
	if code, _, _ := run("add", "relative/path"); code == 0 {
		t.Fatal("relative root should fail")
	}
	if code, _, _ := run("add", filepath.Join(base, "missing")); code == 0 {
		t.Fatal("missing root should fail")
	}
	fileRoot := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(fileRoot, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := run("add", fileRoot); code == 0 {
		t.Fatal("file root should fail")
	}
	if code, _, _ := run("clear"); code != 0 {
		t.Fatal("clear failed")
	}
	code, out, _ = run("list")
	if code != 0 || !strings.Contains(out, "(none)") {
		t.Fatalf("list after clear = %q", out)
	}

	// CLI-written roots are picked up live by an existing manager.
	manager := newFileManager([]string{base}, 100, newFrameRecorder().write)
	manager.rootsPath = rootsFile
	if code, _, _ := run("add", r1); code != 0 {
		t.Fatal("add r1 failed")
	}
	effective := manager.effectiveRoots()
	if len(effective) != 2 || effective[0] != base || effective[1] != r1 {
		t.Fatalf("effective roots = %v", effective)
	}
	manager.CloseAll()
}

func TestFileRootsRemoteGetSet(t *testing.T) {
	base := t.TempDir()
	staticRoot := filepath.Join(base, "static")
	managed1 := filepath.Join(base, "managed1")
	managed2 := filepath.Join(base, "managed2")
	for _, d := range []string{staticRoot, managed1, managed2} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rootsPath := filepath.Join(base, "transfer-roots.json")
	rec := newFrameRecorder()
	mgr := newFileManager([]string{staticRoot}, 1000, rec.write)
	mgr.rootsPath = rootsPath
	defer mgr.CloseAll()

	mgr.HandleRoots(makeEnvelope(t, protocol.TypeFileRootsGet, "roots-get", struct{}{}))
	res := decodeFrame[protocol.FileRootsResult](t, rec.next(t, protocol.TypeFileRootsResult))
	if len(res.Static) != 1 || res.Static[0] != staticRoot || len(res.Persisted) != 0 || len(res.Effective) != 1 || res.MaxBytes != 1000 {
		t.Fatalf("initial roots = %+v", res)
	}

	mgr.HandleRoots(makeEnvelope(t, protocol.TypeFileRootsSet, "roots-set", protocol.FileRootsSetRequest{Roots: []string{managed1, managed1}}))
	res = decodeFrame[protocol.FileRootsResult](t, rec.next(t, protocol.TypeFileRootsResult))
	if res.Code != "" || len(res.Persisted) != 1 || res.Persisted[0] != managed1 || len(res.Effective) != 2 || res.Effective[1] != managed1 {
		t.Fatalf("set roots = %+v", res)
	}
	if roots, err := LoadTransferRootsFile(rootsPath); err != nil || len(roots) != 1 || roots[0] != managed1 {
		t.Fatalf("persisted roots = %v err=%v", roots, err)
	}

	// A fresh manager with no static roots sees persisted roots on list.
	rec2 := newFrameRecorder()
	mgr2 := newFileManager(nil, 1000, rec2.write)
	mgr2.rootsPath = rootsPath
	defer mgr2.CloseAll()
	mgr2.HandleList(makeEnvelope(t, protocol.TypeFileList, "list", protocol.FileListRequest{}))
	list := decodeFrame[protocol.FileListResult](t, rec2.next(t, protocol.TypeFileListResult))
	if len(list.Roots) != 1 || list.Roots[0] != managed1 {
		t.Fatalf("persisted list roots = %+v", list)
	}

	for _, tc := range []struct {
		roots []string
		code  string
	}{
		{[]string{"relative"}, protocol.FileErrInvalid},
		{[]string{filepath.Join(base, "missing")}, protocol.FileErrNotFound},
		{[]string{staticRoot}, ""},
	} {
		mgr.HandleRoots(makeEnvelope(t, protocol.TypeFileRootsSet, "roots-check", protocol.FileRootsSetRequest{Roots: tc.roots}))
		r := decodeFrame[protocol.FileRootsResult](t, rec.next(t, protocol.TypeFileRootsResult))
		if tc.code != "" {
			if r.Code != tc.code {
				t.Fatalf("roots %v code = %q, want %q", tc.roots, r.Code, tc.code)
			}
			if roots, _ := LoadTransferRootsFile(rootsPath); len(roots) != 1 || roots[0] != managed1 {
				t.Fatalf("invalid set changed persisted roots: %v", roots)
			}
		} else if r.Code != "" || len(r.Persisted) != 1 || r.Persisted[0] != staticRoot {
			t.Fatalf("valid set result = %+v", r)
		}
	}

	mgr.HandleRoots(makeEnvelope(t, protocol.TypeFileRootsSet, "roots-clear", protocol.FileRootsSetRequest{Roots: []string{}}))
	res = decodeFrame[protocol.FileRootsResult](t, rec.next(t, protocol.TypeFileRootsResult))
	if res.Code != "" || len(res.Persisted) != 0 || len(res.Effective) != 1 || res.Effective[0] != staticRoot {
		t.Fatalf("clear roots = %+v", res)
	}

	badEnv := protocol.Envelope{Type: protocol.TypeFileRootsSet, ID: "bad", Data: []byte("not-json")}
	mgr.HandleRoots(badEnv)
	bad := decodeFrame[protocol.FileRootsResult](t, rec.next(t, protocol.TypeFileRootsResult))
	if bad.Code != protocol.FileErrInvalid {
		t.Fatalf("invalid JSON roots code = %q", bad.Code)
	}
}

func TestFileManagerLogsMetadataOnly(t *testing.T) {
	old := slog.Default()
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	root := t.TempDir()
	rec := newFrameRecorder()
	mgr := newFileManager([]string{root}, 100, rec.write)
	defer mgr.CloseAll()
	secret := []byte("SECRET_FILE_CONTENT")
	mgr.StartUpload(makeEnvelope(t, protocol.TypeFileUploadStart, "log1", protocol.FileUploadStart{ID: "log1", Dir: root, Name: "secret.txt", Size: int64(len(secret))}))
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	mgr.Dispatch(makeEnvelope(t, protocol.TypeFileUploadChunk, "log1", protocol.FileUploadChunk{ID: "log1", Seq: 1, Data: secret}))
	decodeFrame[protocol.FileAck](t, rec.next(t, protocol.TypeFileAck))
	mgr.Dispatch(makeEnvelope(t, protocol.TypeFileUploadDone, "log1", protocol.FileUploadDone{ID: "log1", Size: int64(len(secret))}))
	decodeFrame[protocol.FileUploadStaged](t, rec.next(t, protocol.TypeFileUploadStaged))
	mgr.Dispatch(makeEnvelope(t, protocol.TypeFileCommit, "log1", protocol.FileCommit{ID: "log1"}))
	decodeFrame[protocol.FileDone](t, rec.next(t, protocol.TypeFileDone))

	out := buf.String()
	for _, want := range []string{`"msg":"file transfer"`, `"direction":"upload"`, `"result":"ok"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("log missing %s: %s", want, out)
		}
	}
	if strings.Contains(out, "SECRET_FILE_CONTENT") {
		t.Fatalf("log leaked file content: %s", out)
	}
}
