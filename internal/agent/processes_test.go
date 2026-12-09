package agent

import "testing"

func TestCollectProcessesLimitAndOrder(t *testing.T) {
	procs := collectProcesses(5)
	if len(procs) > 5 {
		t.Fatalf("got %d processes, want <= 5", len(procs))
	}
	for i := 1; i < len(procs); i++ {
		if procs[i-1].CPU < procs[i].CPU {
			t.Fatalf("processes not sorted by CPU at %d", i)
		}
	}
}
