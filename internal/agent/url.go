package agent

import (
	"fmt"
	"net/url"
)

// ResolveURL turns a server base URL into the agent WebSocket endpoint. A full
// ws:// or wss:// URL is used as-is; http(s) is converted and /agent/ws added.
func ResolveURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/agent/ws"
	}
	return u.String(), nil
}
