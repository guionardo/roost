package agent

import (
	"runtime"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/guionardo/roost/internal/protocol"
)

var agentStarted = time.Now()

// collectMetrics samples CPU since the previous call (gopsutil keeps state).
func collectMetrics() protocol.Metrics {
	percent, _ := cpu.Percent(0, false)
	return buildMetrics(percent)
}

// collectMetricsBlocking waits briefly for a real first CPU reading.
func collectMetricsBlocking() protocol.Metrics {
	percent, _ := cpu.Percent(200*time.Millisecond, false)
	return buildMetrics(percent)
}

func buildMetrics(percent []float64) protocol.Metrics {
	m := protocol.Metrics{IdleSeconds: -1, TS: time.Now().Unix()}
	if len(percent) > 0 {
		m.CPU = percent[0]
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		m.MemUsed = vm.Used
		m.MemTotal = vm.Total
	}
	root := "/"
	if runtime.GOOS == "windows" {
		root = `C:\`
	}
	if du, err := disk.Usage(root); err == nil {
		m.DiskUsed = du.Used
		m.DiskTotal = du.Total
	}
	if up, err := host.Uptime(); err == nil {
		m.UptimeSeconds = up
	}
	m.AgentUptimeSeconds = uint64(time.Since(agentStarted).Seconds())
	return m
}
