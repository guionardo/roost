# ADR-0002: Agent-initiated outbound WebSocket transport

- Status: Accepted
- Date: 2026-12-09

## Context

Monitored machines are frequently behind NAT/firewalls with no inbound ports.
The server must work through a reverse proxy and support long-lived reconnectable
sessions carrying heartbeats, metrics, process lists and terminal I/O.

## Decision

The agent dials the server outbound over `wss://<server>/agent/ws` and
authenticates with a per-machine bearer token (ADR-0005). The server never dials
agents. All traffic is one JSON envelope per frame:

```json
{ "type": "...", "id": "optional-correlation", "data": { ... } }
```

Terminal bytes are base64-encoded inside `data`.

## Consequences

- No inbound ports on monitored machines.
- Server handles many long-lived connections; reverse proxy must allow WS
  upgrade and long idle timeouts (heartbeat keeps them alive).
- JSON framing is simple to debug; base64 adds ~33% to terminal payloads —
  acceptable on LAN, revisit only if latency is measured as a problem.
- Reconnection is the agent's responsibility: exponential backoff forever.

## Alternatives considered

- **Raw TCP + binary framing** — lower overhead, but needs its own port/proxy
  story and a custom protocol.
- **gRPC** — typed streams, but heavier deps and more ceremony for terminal I/O.
- **Server dials agents** — fails behind NAT.
