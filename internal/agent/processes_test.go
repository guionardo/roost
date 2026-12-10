package agent

import (
	"slices"
	"testing"

	"github.com/guionardo/roost/internal/protocol"
)

func TestCollectProcessesLimitAndOrder(t *testing.T) {
	procs := collectProcesses(protocol.ProcessRequest{Limit: 5})
	if len(procs) > 5 {
		t.Fatalf("got %d processes, want <= 5", len(procs))
	}
	for i := 1; i < len(procs); i++ {
		if procs[i-1].CPU < procs[i].CPU {
			t.Fatalf("processes not sorted by CPU at %d", i)
		}
	}
}

func TestQueryProcesses(t *testing.T) {
	all := []protocol.Process{
		{PID: 1, Name: "init", CPU: 1, User: "root"},
		{PID: 42, Name: "nginx", CPU: 10, User: "www-data"},
		{PID: 99, Name: "sshd", CPU: 5, User: "root"},
		{PID: 100, Name: "node", CPU: 10, User: "guionardo"},
	}
	cases := []struct {
		name string
		req  protocol.ProcessRequest
		want []string
	}{
		{"top page", protocol.ProcessRequest{Limit: 2}, []string{"nginx", "node"}},
		{"offset", protocol.ProcessRequest{Limit: 2, Offset: 2}, []string{"sshd", "init"}},
		{"by user", protocol.ProcessRequest{Query: "root"}, []string{"sshd", "init"}},
		{"by name", protocol.ProcessRequest{Query: "NGINX"}, []string{"nginx"}},
		{"by pid", protocol.ProcessRequest{Query: "42"}, []string{"nginx"}},
		{"no match", protocol.ProcessRequest{Query: "missing"}, []string{}},
		{"past end", protocol.ProcessRequest{Offset: 10}, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := queryProcesses(slices.Clone(all), tc.req)
			names := make([]string, len(got))
			for i, p := range got {
				names[i] = p.Name
			}
			if !slices.Equal(names, tc.want) {
				t.Fatalf("got %v, want %v", names, tc.want)
			}
		})
	}
}
