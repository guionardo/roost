package agent

import "github.com/guionardo/roost/internal/protocol"

// ResolveURL turns a server base URL into the agent WebSocket endpoint.
func ResolveURL(raw string) (string, error) {
	return protocol.ResolveAgentURL(raw)
}
