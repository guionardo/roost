package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/guionardo/roost/internal/protocol"
)

type fileManager struct {
	roots     []string
	rootsPath string
	maxBytes  int64
	write     func(typ, id string, v any) error

	mu        sync.Mutex
	rootsMu   sync.Mutex
	transfers map[string]chan protocol.Envelope
	closed    bool
}

func newFileManager(roots []string, maxBytes int64, write func(typ, id string, v any) error) *fileManager {
	if maxBytes <= 0 {
		maxBytes = defaultTransferMaxBytes
	}
	return &fileManager{
		roots:     NormalizeTransferRoots(roots),
		maxBytes:  maxBytes,
		write:     write,
		transfers: make(map[string]chan protocol.Envelope),
	}
}

func (m *fileManager) broadcast(typ, id string, v any) error {
	if m == nil || m.write == nil {
		return nil
	}
	return m.write(typ, id, v)
}

func (m *fileManager) sendFileError(id, code, message string) {
	_ = m.broadcast(protocol.TypeFileError, id, protocol.FileError{ID: id, Code: code, Message: message})
}

func (m *fileManager) logTransfer(direction, path string, size int64, result string) {
	if result == "ok" {
		slog.Info("file transfer", "direction", direction, "path", path, "size", size, "result", result)
		return
	}
	slog.Warn("file transfer", "direction", direction, "path", path, "size", size, "result", result)
}

func (m *fileManager) addTransfer(id string) (chan protocol.Envelope, bool) {
	ch := make(chan protocol.Envelope, 8)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, false
	}
	if _, exists := m.transfers[id]; exists {
		return nil, false
	}
	m.transfers[id] = ch
	return ch, true
}

func (m *fileManager) finishTransfer(id string, ch chan protocol.Envelope) {
	m.mu.Lock()
	if m.transfers[id] == ch {
		delete(m.transfers, id)
	}
	m.mu.Unlock()
}

func (m *fileManager) Dispatch(env protocol.Envelope) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	ch := m.transfers[env.ID]
	if ch == nil {
		return
	}
	select {
	case ch <- env:
	default:
	}
}

func (m *fileManager) CloseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for id, ch := range m.transfers {
		close(ch)
		delete(m.transfers, id)
	}
}

func (m *fileManager) HandleList(env protocol.Envelope) {
	res := protocol.FileListResult{
		Separator: string(filepath.Separator),
		Roots:     m.effectiveRoots(),
		MaxBytes:  m.maxBytes,
	}
	var req protocol.FileListRequest
	if err := protocol.Into(env, &req); err != nil {
		res.Code = protocol.FileErrInvalid
		res.Error = "invalid list request: " + err.Error()
		_ = m.broadcast(protocol.TypeFileListResult, env.ID, res)
		return
	}
	res.Path = req.Path
	if req.Path == "" {
		_ = m.broadcast(protocol.TypeFileListResult, env.ID, res)
		return
	}
	root, rel, rootPath, err := m.resolveRoot(req.Path)
	if err != nil {
		res.Code = fileErrorCode(err)
		res.Error = err.Error()
		_ = m.broadcast(protocol.TypeFileListResult, env.ID, res)
		return
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(rel)
	if err != nil {
		res.Code = fileErrorCode(err)
		res.Error = err.Error()
		_ = m.broadcast(protocol.TypeFileListResult, env.ID, res)
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		res.Code = fileErrorCode(err)
		res.Error = err.Error()
		_ = m.broadcast(protocol.TypeFileListResult, env.ID, res)
		return
	}
	if !info.IsDir() {
		res.Code = protocol.FileErrInvalid
		res.Error = "not a directory"
		_ = m.broadcast(protocol.TypeFileListResult, env.ID, res)
		return
	}
	dirEntries, err := f.ReadDir(-1)
	if err != nil {
		res.Code = fileErrorCode(err)
		res.Error = err.Error()
		_ = m.broadcast(protocol.TypeFileListResult, env.ID, res)
		return
	}
	res.Path = absoluteUnderRoot(rootPath, rel)
	if rel != "." {
		parentRel := filepath.Dir(rel)
		if parentRel == "." {
			res.Parent = rootPath
		} else {
			res.Parent = absoluteUnderRoot(rootPath, parentRel)
		}
	}
	entries := make([]protocol.FileEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		entryRel := joinRel(rel, name)
		entry := protocol.FileEntry{
			Name:      name,
			Path:      filepath.Join(rootPath, entryRel),
			IsDir:     de.IsDir(),
			IsSymlink: de.Type()&os.ModeSymlink != 0,
		}
		if fi, err := root.Lstat(entryRel); err == nil {
			entry.IsDir = fi.IsDir()
			entry.IsSymlink = fi.Mode()&os.ModeSymlink != 0
			entry.Size = fi.Size()
			entry.Modified = fi.ModTime().Unix()
		} else if fi, err := de.Info(); err == nil {
			entry.Modified = fi.ModTime().Unix()
			if !entry.IsDir && !entry.IsSymlink {
				entry.Size = fi.Size()
			}
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		li, lj := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if li == lj {
			return entries[i].Name < entries[j].Name
		}
		return li < lj
	})
	res.Entries = entries
	_ = m.broadcast(protocol.TypeFileListResult, env.ID, res)
}

func (m *fileManager) HandleStat(env protocol.Envelope) {
	res := protocol.FileStatResult{}
	var req protocol.FileStatRequest
	if err := protocol.Into(env, &req); err != nil {
		res.Code = protocol.FileErrInvalid
		res.Error = "invalid stat request: " + err.Error()
		_ = m.broadcast(protocol.TypeFileStatResult, env.ID, res)
		return
	}
	res.Path = req.Path
	root, rel, rootPath, err := m.resolveRoot(req.Path)
	if err != nil {
		res.Code = fileErrorCode(err)
		res.Error = err.Error()
		_ = m.broadcast(protocol.TypeFileStatResult, env.ID, res)
		return
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(rel)
	if err != nil {
		res.Code = fileErrorCode(err)
		res.Error = err.Error()
		_ = m.broadcast(protocol.TypeFileStatResult, env.ID, res)
		return
	}
	res.Path = absoluteUnderRoot(rootPath, rel)
	res.Name = info.Name()
	res.IsDir = info.IsDir()
	res.IsSymlink = info.Mode()&os.ModeSymlink != 0
	res.Size = info.Size()
	res.Modified = info.ModTime().Unix()
	_ = m.broadcast(protocol.TypeFileStatResult, env.ID, res)
}

func (m *fileManager) StartDownload(env protocol.Envelope) {
	var req protocol.FileDownloadStart
	if err := protocol.Into(env, &req); err != nil || req.ID == "" {
		id := env.ID
		if id == "" {
			id = req.ID
		}
		m.sendFileError(id, protocol.FileErrInvalid, "invalid download start")
		return
	}
	ch, ok := m.addTransfer(req.ID)
	if !ok {
		m.sendFileError(req.ID, protocol.FileErrInvalid, "transfer already active or agent closing")
		return
	}
	go func() {
		defer m.finishTransfer(req.ID, ch)
		m.download(req, ch)
	}()
}

func (m *fileManager) waitDownloadAck(id string, ch chan protocol.Envelope, seq uint64) bool {
	for {
		env, ok := <-ch
		if !ok {
			return false
		}
		switch env.Type {
		case protocol.TypeFileCancel, protocol.TypeFileError:
			return false
		case protocol.TypeFileAck:
			var ack protocol.FileAck
			return protocol.Into(env, &ack) == nil && ack.ID == id && ack.Seq == seq
		}
	}
}

func (m *fileManager) download(req protocol.FileDownloadStart, ch chan protocol.Envelope) {
	result := "error"
	var size int64
	defer func() { m.logTransfer("download", req.Path, size, result) }()

	root, rel, rootPath, err := m.resolveRoot(req.Path)
	if err != nil {
		m.sendFileError(req.ID, fileErrorCode(err), err.Error())
		return
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(rel)
	if err != nil {
		m.sendFileError(req.ID, fileErrorCode(err), err.Error())
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		m.sendFileError(req.ID, fileErrorCode(err), err.Error())
		return
	}
	if !info.Mode().IsRegular() {
		m.sendFileError(req.ID, protocol.FileErrInvalid, "not a regular file")
		return
	}
	size = info.Size()
	if size > m.maxBytes {
		m.sendFileError(req.ID, protocol.FileErrTooLarge, fmt.Sprintf("file size %d exceeds maximum %d", size, m.maxBytes))
		return
	}
	hasher := sha256.New()
	buf := make([]byte, transferChunkSize)
	if _, err := io.CopyBuffer(hasher, f, buf); err != nil {
		m.sendFileError(req.ID, fileErrorCode(err), err.Error())
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		m.sendFileError(req.ID, fileErrorCode(err), err.Error())
		return
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	if err := m.broadcast(protocol.TypeFileDownloadMeta, req.ID, protocol.FileDownloadMeta{
		ID:       req.ID,
		Path:     absoluteUnderRoot(rootPath, rel),
		Name:     filepath.Base(req.Path),
		SHA256:   sum,
		Size:     size,
		Modified: info.ModTime().Unix(),
	}); err != nil {
		return
	}

	var seq uint64
	if size == 0 {
		seq = 1
		if err := m.broadcast(protocol.TypeFileDownloadChunk, req.ID, protocol.FileDownloadChunk{ID: req.ID, Seq: seq, EOF: true}); err != nil {
			return
		}
		if !m.waitDownloadAck(req.ID, ch, seq) {
			result = "cancelled"
			return
		}
		result = "ok"
		return
	}

	var sent int64
	for {
		n, readErr := f.Read(buf)
		if n > 0 || readErr == io.EOF {
			if readErr == io.EOF && sent+int64(n) != size {
				m.sendFileError(req.ID, protocol.FileErrIO, "unexpected end of file")
				return
			}
			eof := readErr == io.EOF || sent+int64(n) >= size
			seq++
			data := append([]byte(nil), buf[:n]...)
			if err := m.broadcast(protocol.TypeFileDownloadChunk, req.ID, protocol.FileDownloadChunk{ID: req.ID, Seq: seq, Data: data, EOF: eof}); err != nil {
				return
			}
			if !m.waitDownloadAck(req.ID, ch, seq) {
				result = "cancelled"
				return
			}
			sent += int64(n)
			if eof {
				result = "ok"
				return
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				return
			}
			m.sendFileError(req.ID, fileErrorCode(readErr), readErr.Error())
			return
		}
	}
}

func (m *fileManager) StartUpload(env protocol.Envelope) {
	var req protocol.FileUploadStart
	if err := protocol.Into(env, &req); err != nil || req.ID == "" {
		id := env.ID
		if id == "" {
			id = req.ID
		}
		m.sendFileError(id, protocol.FileErrInvalid, "invalid upload start")
		return
	}
	ch, ok := m.addTransfer(req.ID)
	if !ok {
		m.sendFileError(req.ID, protocol.FileErrInvalid, "transfer already active or agent closing")
		return
	}
	go func() {
		defer m.finishTransfer(req.ID, ch)
		m.upload(req, ch)
	}()
}

func createUploadTemp(root *os.Root, relDir string) (string, *os.File, error) {
	for range 8 {
		b := make([]byte, 8)
		if _, err := rand.Read(b); err != nil {
			return "", nil, err
		}
		rel := joinRel(relDir, ".roost-upload-"+hex.EncodeToString(b)+".tmp")
		f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			return rel, f, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, err
		}
	}
	return "", nil, fmt.Errorf("%w: could not create temp file", os.ErrExist)
}

func (m *fileManager) upload(req protocol.FileUploadStart, ch chan protocol.Envelope) {
	result := "error"
	logged := false
	var finalSize int64
	logPath := filepath.Join(req.Dir, req.Name)
	defer func() {
		if !logged {
			m.logTransfer("upload", logPath, finalSize, result)
		}
	}()
	fail := func(code, message string) {
		m.sendFileError(req.ID, code, message)
		result = "error"
	}
	if err := validateTransferName(req.Name); err != nil {
		fail(fileErrorCode(err), err.Error())
		return
	}
	root, relDir, rootPath, err := m.resolveRoot(req.Dir)
	if err != nil {
		fail(fileErrorCode(err), err.Error())
		return
	}
	defer func() { _ = root.Close() }()
	dirInfo, err := root.Lstat(relDir)
	if err != nil {
		fail(fileErrorCode(err), err.Error())
		return
	}
	if !dirInfo.IsDir() {
		fail(protocol.FileErrInvalid, "destination is not a directory")
		return
	}
	if req.Size > m.maxBytes {
		fail(protocol.FileErrTooLarge, fmt.Sprintf("declared size %d exceeds maximum %d", req.Size, m.maxBytes))
		return
	}
	destRel := joinRel(relDir, req.Name)
	logPath = absoluteUnderRoot(rootPath, destRel)
	if _, err := root.Lstat(destRel); err == nil {
		if !req.Overwrite {
			fail(protocol.FileErrExists, "destination already exists")
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		fail(fileErrorCode(err), err.Error())
		return
	}
	tempRel, tempFile, err := createUploadTemp(root, relDir)
	if err != nil {
		fail(fileErrorCode(err), err.Error())
		return
	}
	tempOpen := true
	committed := false
	defer func() {
		if tempOpen {
			_ = tempFile.Close()
		}
		if !committed {
			_ = root.Remove(tempRel)
		}
	}()

	hasher := sha256.New()
	var total int64
	if err := m.broadcast(protocol.TypeFileAck, req.ID, protocol.FileAck{ID: req.ID, Seq: 0}); err != nil {
		return
	}
	expectedSeq := uint64(1)
	for {
		env, ok := <-ch
		if !ok {
			result = "cancelled"
			return
		}
		switch env.Type {
		case protocol.TypeFileCancel:
			result = "cancelled"
			return
		case protocol.TypeFileError:
			result = "error"
			return
		case protocol.TypeFileUploadChunk:
			var chunk protocol.FileUploadChunk
			if protocol.Into(env, &chunk) != nil || chunk.ID != req.ID || chunk.Seq != expectedSeq {
				fail(protocol.FileErrInvalid, "out-of-order upload chunk")
				return
			}
			if total+int64(len(chunk.Data)) > m.maxBytes {
				fail(protocol.FileErrTooLarge, fmt.Sprintf("upload exceeds maximum %d bytes", m.maxBytes))
				return
			}
			if _, err := tempFile.Write(chunk.Data); err != nil {
				fail(fileErrorCode(err), err.Error())
				return
			}
			_, _ = hasher.Write(chunk.Data)
			total += int64(len(chunk.Data))
			if err := m.broadcast(protocol.TypeFileAck, req.ID, protocol.FileAck{ID: req.ID, Seq: chunk.Seq}); err != nil {
				return
			}
			expectedSeq++
		case protocol.TypeFileUploadDone:
			var done protocol.FileUploadDone
			if protocol.Into(env, &done) != nil || done.ID != req.ID {
				fail(protocol.FileErrInvalid, "invalid upload done frame")
				return
			}
			if (req.Size >= 0 && total != req.Size) || total != done.Size {
				fail(protocol.FileErrInvalid, "upload size mismatch")
				return
			}
			if err := tempFile.Sync(); err != nil {
				fail(fileErrorCode(err), err.Error())
				return
			}
			if err := tempFile.Close(); err != nil {
				tempOpen = false
				fail(fileErrorCode(err), err.Error())
				return
			}
			tempOpen = false
			sum := hex.EncodeToString(hasher.Sum(nil))
			if err := m.broadcast(protocol.TypeFileUploadStaged, req.ID, protocol.FileUploadStaged{ID: req.ID, SHA256: sum, Size: total}); err != nil {
				return
			}
			for {
				env, ok := <-ch
				if !ok {
					result = "cancelled"
					return
				}
				switch env.Type {
				case protocol.TypeFileCancel, protocol.TypeFileError:
					if env.Type == protocol.TypeFileCancel {
						result = "cancelled"
					}
					return
				case protocol.TypeFileCommit:
					var commit protocol.FileCommit
					if protocol.Into(env, &commit) != nil || commit.ID != req.ID {
						fail(protocol.FileErrInvalid, "invalid commit frame")
						return
					}
					var commitErr error
					if req.Overwrite {
						commitErr = root.Rename(tempRel, destRel)
						if commitErr == nil {
							committed = true
						}
					} else {
						commitErr = root.Link(tempRel, destRel)
						if commitErr == nil {
							committed = true
							if rmErr := root.Remove(tempRel); rmErr != nil {
								slog.Warn("file transfer temp remove failed", "path", tempRel, "err", rmErr)
							}
						}
					}
					if commitErr != nil {
						fail(fileErrorCode(commitErr), commitErr.Error())
						return
					}
					finalSize = total
					result = "ok"
					m.logTransfer("upload", logPath, finalSize, result)
					logged = true
					_ = m.broadcast(protocol.TypeFileDone, req.ID, protocol.FileDone{
						ID:     req.ID,
						Path:   absoluteUnderRoot(rootPath, destRel),
						SHA256: sum,
						Size:   total,
					})
					return
				default:
					fail(protocol.FileErrInvalid, "unexpected upload frame")
					return
				}
			}
		default:
			fail(protocol.FileErrInvalid, "unexpected upload frame")
			return
		}
	}
}
