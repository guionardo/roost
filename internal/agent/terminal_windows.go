//go:build windows

package agent

import "errors"

var errTerminalUnsupported = errors.New("terminal is not supported on windows yet")

type ptyProcess struct{}

func startPTY(uint16, uint16) (*ptyProcess, error) { return nil, errTerminalUnsupported }

func (p *ptyProcess) Read([]byte) (int, error)    { return 0, errTerminalUnsupported }
func (p *ptyProcess) Write([]byte) (int, error)   { return 0, errTerminalUnsupported }
func (p *ptyProcess) Resize(uint16, uint16) error { return errTerminalUnsupported }
func (p *ptyProcess) Close()                      {}
func (p *ptyProcess) Wait() int                   { return -1 }
