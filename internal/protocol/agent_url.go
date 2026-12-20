package protocol

import (
	"fmt"
	"net/url"
	"strings"
)

// ResolveAgentURL turns a server base URL into the agent WebSocket endpoint.
// A full ws:// or wss:// URL is used as-is; http(s) is converted and
// /agent/ws is added when no path is provided.
func ResolveAgentURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if u.User != nil {
		return "", fmt.Errorf("server URL must not include credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("server URL must not include a query or fragment")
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
	if u.Host == "" {
		return "", fmt.Errorf("server host is required")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/agent/ws"
	}
	return u.String(), nil
}
