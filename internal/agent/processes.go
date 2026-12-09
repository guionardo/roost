package agent

import (
	"cmp"
	"slices"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/guionardo/roost/internal/protocol"
)

type candidate struct {
	pid int32
	cpu float64
	mem float32
}

// collectProcesses samples twice so CPUPercent has a delta, then returns the
// top processes by CPU. Name and user are fetched only for the survivors.
func collectProcesses(limit int) []protocol.Process {
	procs, err := process.Processes()
	if err != nil {
		return nil
	}
	byPID := make(map[int32]*process.Process, len(procs))
	for _, p := range procs {
		byPID[p.Pid] = p
		_, _ = p.CPUPercent()
	}
	time.Sleep(200 * time.Millisecond)

	candidates := make([]candidate, 0, len(procs))
	for pid, p := range byPID {
		cpu, _ := p.CPUPercent()
		mem, _ := p.MemoryPercent()
		candidates = append(candidates, candidate{pid: pid, cpu: cpu, mem: mem})
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		return cmp.Compare(b.cpu, a.cpu)
	})
	if limit > 0 && len(candidates) > limit {
		candidates = candidates[:limit]
	}

	out := make([]protocol.Process, 0, len(candidates))
	for _, c := range candidates {
		p := byPID[c.pid]
		name, _ := p.Name()
		user, _ := p.Username()
		out = append(out, protocol.Process{PID: c.pid, Name: name, CPU: c.cpu, Mem: c.mem, User: user})
	}
	return out
}
