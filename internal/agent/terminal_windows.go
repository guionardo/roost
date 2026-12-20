//go:build windows

package agent

import (
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

type ptyProcess struct {
	mu        sync.Mutex
	hpc       windows.Handle
	in        *os.File
	out       *os.File
	proc      windows.Handle
	closeOnce sync.Once
}

func startPTY(cols, rows uint16) (*ptyProcess, error) {
	var inRead, inWrite, outRead, outWrite windows.Handle
	sa := &windows.SecurityAttributes{
		Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		InheritHandle: 1,
	}
	if err := windows.CreatePipe(&inRead, &inWrite, sa, 0); err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	if err := windows.CreatePipe(&outRead, &outWrite, sa, 0); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}

	var hpc windows.Handle
	size := windows.Coord{X: coord(cols, 80), Y: coord(rows, 24)}
	if err := windows.CreatePseudoConsole(size, inRead, outWrite, 0, &hpc); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		_ = windows.CloseHandle(outWrite)
		return nil, fmt.Errorf("CreatePseudoConsole: %w", err)
	}
	_ = windows.CloseHandle(inRead)
	_ = windows.CloseHandle(outWrite)

	shell := os.Getenv("COMSPEC")
	if shell == "" {
		shell = "cmd.exe"
	}
	commandLine, err := windows.UTF16PtrFromString(shell)
	if err != nil {
		cleanupStart(hpc, inWrite, outRead)
		return nil, fmt.Errorf("shell command line: %w", err)
	}
	var currentDir *uint16
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		// Dedicated service accounts may not have a profile directory yet.
		if info, err := os.Stat(home); err == nil && info.IsDir() {
			currentDir, _ = windows.UTF16PtrFromString(home)
		}
	}

	si := windows.StartupInfoEx{}
	si.Cb = uint32(unsafe.Sizeof(si))
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		cleanupStart(hpc, inWrite, outRead)
		return nil, fmt.Errorf("attribute list: %w", err)
	}
	defer attrs.Delete()
	// UpdateProcThreadAttribute expects the HPCON value itself as lpValue.
	hpcValue := *(*unsafe.Pointer)(unsafe.Pointer(&hpc))
	if err := attrs.Update(
		windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE,
		hpcValue,
		unsafe.Sizeof(hpc),
	); err != nil {
		cleanupStart(hpc, inWrite, outRead)
		return nil, fmt.Errorf("pseudoconsole attribute: %w", err)
	}
	si.ProcThreadAttributeList = attrs.List()

	var pi windows.ProcessInformation
	if err := windows.CreateProcess(
		nil,
		commandLine,
		nil,
		nil,
		false,
		windows.EXTENDED_STARTUPINFO_PRESENT,
		nil,
		currentDir,
		&si.StartupInfo,
		&pi,
	); err != nil {
		cleanupStart(hpc, inWrite, outRead)
		return nil, fmt.Errorf("CreateProcess: %w", err)
	}
	_ = windows.CloseHandle(pi.Thread)

	return &ptyProcess{
		hpc:  hpc,
		in:   os.NewFile(uintptr(inWrite), "conpty-input"),
		out:  os.NewFile(uintptr(outRead), "conpty-output"),
		proc: pi.Process,
	}, nil
}

func cleanupStart(hpc, inWrite, outRead windows.Handle) {
	_ = windows.CloseHandle(inWrite)
	_ = windows.CloseHandle(outRead)
	windows.ClosePseudoConsole(hpc)
}

func coord(value, fallback uint16) int16 {
	if value == 0 {
		value = fallback
	}
	if value > 32767 {
		value = 32767
	}
	return int16(value)
}

func (p *ptyProcess) Read(b []byte) (int, error) {
	if p.out == nil {
		return 0, os.ErrClosed
	}
	return p.out.Read(b)
}

func (p *ptyProcess) Write(b []byte) (int, error) {
	if p.in == nil {
		return 0, os.ErrClosed
	}
	return p.in.Write(b)
}

func (p *ptyProcess) Resize(cols, rows uint16) error {
	p.mu.Lock()
	hpc := p.hpc
	p.mu.Unlock()
	if hpc == 0 {
		return os.ErrClosed
	}
	return windows.ResizePseudoConsole(hpc, windows.Coord{
		X: coord(cols, 80),
		Y: coord(rows, 24),
	})
}

func (p *ptyProcess) Close() {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		hpc := p.hpc
		p.hpc = 0
		proc := p.proc
		p.mu.Unlock()

		if p.in != nil {
			_ = p.in.Close()
		}
		if p.out != nil {
			_ = p.out.Close()
		}
		if proc != 0 {
			_ = windows.TerminateProcess(proc, 1)
		}
		if hpc != 0 {
			windows.ClosePseudoConsole(hpc)
		}
	})
}

func (p *ptyProcess) Wait() int {
	p.mu.Lock()
	proc := p.proc
	p.mu.Unlock()
	if proc == 0 {
		return -1
	}
	_, _ = windows.WaitForSingleObject(proc, windows.INFINITE)
	var code uint32
	_ = windows.GetExitCodeProcess(proc, &code)
	p.mu.Lock()
	if p.proc == proc {
		p.proc = 0
	}
	p.mu.Unlock()
	_ = windows.CloseHandle(proc)
	return int(int32(code))
}
