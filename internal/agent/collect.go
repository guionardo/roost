package agent

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/guionardo/roost/internal/protocol"
)

var agentStarted = time.Now()

// collectMetrics samples CPU since the previous call (gopsutil keeps state).
func collectMetrics(ctx context.Context) protocol.Metrics {
	percent, _ := cpu.Percent(0, false)
	return buildMetrics(ctx, percent)
}

// collectMetricsBlocking waits briefly for a real first CPU reading.
func collectMetricsBlocking(ctx context.Context) protocol.Metrics {
	percent, _ := cpu.Percent(200*time.Millisecond, false)
	return buildMetrics(ctx, percent)
}

func buildMetrics(ctx context.Context, percent []float64) protocol.Metrics {
	m := protocol.Metrics{TS: time.Now().Unix()}
	idleCh := make(chan float64, 1)
	foregroundCh := make(chan string, 1)
	go func() { idleCh <- collectIdleSeconds(ctx) }()
	go func() { foregroundCh <- collectForeground(ctx) }()
	m.IdleSeconds = <-idleCh
	m.Foreground = <-foregroundCh
	if len(percent) > 0 {
		m.CPU = percent[0]
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		m.MemUsed = vm.Used
		m.MemTotal = vm.Total
	}
	m.Disks = collectDisks()
	if len(m.Disks) > 0 {
		root := m.Disks[0]
		for _, d := range m.Disks {
			if isRootMount(d.Mount) {
				root = d
				break
			}
		}
		m.DiskUsed = root.Used
		m.DiskTotal = root.Total
	}
	if up, err := host.Uptime(); err == nil {
		m.UptimeSeconds = up
	}
	m.AgentUptimeSeconds = uint64(time.Since(agentStarted).Seconds())
	return m
}

func collectDisks() []protocol.DiskUsage {
	parts, err := disk.Partitions(false)
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{}, len(parts))
	disks := make([]protocol.DiskUsage, 0, len(parts))
	for _, p := range parts {
		if p.Mountpoint == "" || !realFS(p.Fstype) {
			continue
		}
		if runtime.GOOS == "darwin" &&
			strings.HasPrefix(p.Mountpoint, "/System/Volumes/") &&
			p.Mountpoint != "/System/Volumes/Data" {
			continue
		}
		if _, ok := seen[p.Mountpoint]; ok {
			continue
		}
		usage, err := disk.Usage(p.Mountpoint)
		if err != nil || usage.Total == 0 {
			continue
		}
		seen[p.Mountpoint] = struct{}{}
		disks = append(disks, protocol.DiskUsage{
			Device: p.Device,
			Mount:  p.Mountpoint,
			FSType: p.Fstype,
			Used:   usage.Used,
			Free:   usage.Free,
			Total:  usage.Total,
		})
	}
	if len(disks) == 0 {
		root := "/"
		if runtime.GOOS == "windows" {
			root = `C:\`
		}
		if usage, err := disk.Usage(root); err == nil && usage.Total > 0 {
			disks = append(disks, protocol.DiskUsage{
				Mount: root,
				Used:  usage.Used,
				Free:  usage.Free,
				Total: usage.Total,
			})
		}
	}
	slices.SortFunc(disks, func(a, b protocol.DiskUsage) int {
		return strings.Compare(a.Mount, b.Mount)
	})
	return disks
}

func isRootMount(mount string) bool {
	if runtime.GOOS == "windows" {
		return strings.HasPrefix(strings.ToUpper(mount), "C:")
	}
	return mount == "/"
}

func realFS(fstype string) bool {
	switch strings.ToLower(fstype) {
	case "tmpfs", "devtmpfs", "proc", "sysfs", "devpts", "cgroup", "cgroup2",
		"overlay", "squashfs", "ramfs", "rootfs", "securityfs", "debugfs",
		"tracefs", "pstore", "bpf", "configfs", "fusectl", "mqueue",
		"hugetlbfs", "autofs", "binfmt_misc", "nsfs", "rpc_pipefs",
		"selinuxfs", "efivarfs", "devfs", "fuse.gvfsd-fuse", "fuse.portal":
		return false
	}
	return true
}
