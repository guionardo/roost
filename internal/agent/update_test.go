package agent

import "testing"

func TestHTTPBase(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"ws://host:8080/agent/ws", "http://host:8080"},
		{"wss://host/agent/ws", "https://host"},
		{"http://host:1", "http://host:1"},
		{"https://host/", "https://host"},
	}
	for _, tc := range cases {
		got, err := httpBase(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("httpBase(%q) = %q,%v; want %q", tc.in, got, err, tc.want)
		}
	}
	if _, err := httpBase("ftp://host"); err == nil {
		t.Fatal("unsupported scheme should error")
	}
}

func TestUpdateKeyFor(t *testing.T) {
	cases := []struct{ goos, goarch, want string }{
		{"linux", "arm", "linux/armv7"},
		{"linux", "amd64", "linux/amd64"},
		{"darwin", "arm64", "darwin/arm64"},
		{"windows", "amd64", "windows/amd64"},
	}
	for _, tc := range cases {
		if got := updateKeyFor(tc.goos, tc.goarch); got != tc.want {
			t.Errorf("updateKeyFor(%q,%q) = %q; want %q", tc.goos, tc.goarch, got, tc.want)
		}
	}
}
