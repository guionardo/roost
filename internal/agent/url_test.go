package agent

import "testing"

func TestResolveURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"http://host:8080", "ws://host:8080/agent/ws"},
		{"https://host", "wss://host/agent/ws"},
		{"ws://host:9/custom", "ws://host:9/custom"},
		{"wss://host/agent/ws", "wss://host/agent/ws"},
		{"http://host:8080/", "ws://host:8080/agent/ws"},
	}
	for _, tc := range cases {
		got, err := ResolveURL(tc.in)
		if err != nil {
			t.Errorf("ResolveURL(%q) error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ResolveURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if _, err := ResolveURL("ftp://host"); err == nil {
		t.Fatal("unsupported scheme should error")
	}
	for _, bad := range []string{"http://user:pass@host", "https://host/path?x=1", "https://host/path#frag", "https://", " "} {
		if _, err := ResolveURL(bad); err == nil {
			t.Errorf("ResolveURL(%q) should error", bad)
		}
	}
}
