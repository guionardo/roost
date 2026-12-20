package main

import "testing"

func TestAssetKey(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"roost-agent_linux_armv7", "linux/armv7", true},
		{"roost-agent_linux_amd64", "linux/amd64", true},
		{"roost-agent_darwin_arm64", "darwin/arm64", true},
		{"roost-agent_windows_amd64.exe", "windows/amd64", true},
		{"roost-agent_windows_idle.exe", "windows/idle", true},
		{"roost_linux_armv7", "", false},
		{"roost-agent_bad", "", false},
	}
	for _, tc := range cases {
		got, ok := assetKey(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("assetKey(%q) = %q,%v; want %q,%v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
