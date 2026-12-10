package server

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ServerStats is the server's own runtime footprint, exposed on /api/server and
// /metrics. RSS is read from /proc on Linux and approximated elsewhere.
type ServerStats struct {
	Version        string  `json:"version"`
	UptimeSeconds  uint64  `json:"uptime_seconds"`
	Goroutines     int     `json:"goroutines"`
	RSSBytes       uint64  `json:"rss_bytes"`
	HeapAllocBytes uint64  `json:"heap_alloc_bytes"`
	HeapSysBytes   uint64  `json:"heap_sys_bytes"`
	GCCount        uint32  `json:"gc_count"`
	GCPauseSeconds float64 `json:"gc_pause_seconds"`
}

func (s *Server) selfStats() ServerStats {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	var uptime uint64
	if !s.startedAt.IsZero() {
		uptime = uint64(time.Since(s.startedAt).Seconds())
	}
	rss := processRSS()
	if rss == 0 {
		rss = mem.Sys
	}
	return ServerStats{
		Version:        Version,
		UptimeSeconds:  uptime,
		Goroutines:     runtime.NumGoroutine(),
		RSSBytes:       rss,
		HeapAllocBytes: mem.HeapAlloc,
		HeapSysBytes:   mem.HeapSys,
		GCCount:        mem.NumGC,
		GCPauseSeconds: float64(mem.PauseTotalNs) / float64(time.Second),
	}
}

func processRSS() uint64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	return 0
}
