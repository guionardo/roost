package agent

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/guionardo/roost/internal/protocol"
)

const processSampleWindow = 500 * time.Millisecond

// collectProcesses samples twice so CPUPercent has a delta, then filters and
// returns a page sorted by CPU. Name and user are fetched for every process so
// search can find entries outside the top page.
func collectProcesses(req protocol.ProcessRequest) []protocol.Process {
	procs, err := process.Processes()
	if err != nil {
		return nil
	}
	byPID := make(map[int32]*process.Process, len(procs))
	for _, p := range procs {
		byPID[p.Pid] = p
		_, _ = p.CPUPercent()
	}
	time.Sleep(processSampleWindow)

	out := make([]protocol.Process, 0, len(procs))
	for pid, p := range byPID {
		cpu, _ := p.CPUPercent()
		mem, _ := p.MemoryPercent()
		name, _ := p.Name()
		user, _ := p.Username()
		out = append(out, protocol.Process{PID: pid, Name: name, CPU: cpu, Mem: mem, User: user})
	}
	return queryProcesses(out, req)
}

func queryProcesses(procs []protocol.Process, req protocol.ProcessRequest) []protocol.Process {
	limit := req.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset := max(0, req.Offset)
	query := strings.ToLower(strings.TrimSpace(req.Query))
	if query != "" {
		filtered := make([]protocol.Process, 0, len(procs))
		for _, p := range procs {
			if processMatches(p, query) {
				filtered = append(filtered, p)
			}
		}
		procs = filtered
	}
	slices.SortFunc(procs, func(a, b protocol.Process) int {
		if byCPU := cmp.Compare(b.CPU, a.CPU); byCPU != 0 {
			return byCPU
		}
		return strings.Compare(a.Name, b.Name)
	})
	if offset >= len(procs) {
		return []protocol.Process{}
	}
	procs = procs[offset:]
	if len(procs) > limit {
		procs = procs[:limit]
	}
	return procs
}

func processMatches(p protocol.Process, query string) bool {
	return strings.Contains(strings.ToLower(p.Name), query) ||
		strings.Contains(strings.ToLower(p.User), query) ||
		strings.Contains(strconv.FormatInt(int64(p.PID), 10), query)
}
