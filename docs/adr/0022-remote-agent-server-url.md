# ADR-0022: Remote agent server address switching

- Status: Accepted
- Date: 2026-12-20

## Context

Agents are installed with `-server` / `ROOST_SERVER` pointing at one URL. The
same Roost server may be reachable both on the LAN (for example
`http://192.168.88.55:8080`) and through a Cloudflare Tunnel (for example
`https://roost.guiosoft.info`). Moving a machine from one URL to the other
previously required editing its service configuration over a terminal and
restarting the agent. Operators should be able to switch the address from the
dashboard without direct machine access, and the setting must survive agent
restarts.

A wrong address or a different server that rejects the machine token would
strand the agent away from both servers, so the change must be validated before
the old connection is dropped.

## Decision

- **Persisted override:** the agent stores the resolved WebSocket endpoint in
  `server-url.json` next to its log/status files (per-OS state directory, 0600,
  atomic temp file + rename). On startup the persisted file overrides
  `-server` / `ROOST_SERVER`; if it is missing or corrupt the startup value is
  used. Only one override exists.
- **Preflight probe:** before saving, the agent requests
  `GET /agent/probe` from the candidate server with its existing machine token
  in `Authorization: Bearer ...`. The endpoint returns 200
  `{"status":"ok"}` only when the token resolves to a machine; it neither
  upgrades to a WebSocket nor registers a second connection. Invalid URLs,
  unreachable servers and rejected tokens leave the current connection and
  persisted file untouched.
- **Protocol:** `set_server_url` carries `{"url":"..."}` and the agent replies
  with `server_url_result` (`url`, `previous`, or `code`/`error`) before closing
  the session to reconnect to the new endpoint. This follows the same
  auth-only request/response pattern as terminal close and not the file channel
  data path.
- **Server API/UI:** `PUT /api/machines/{id}/server-url` with `{"url":"..."}`
  requires an `operator`/`admin` session and an online agent. The server
  validates/normalizes the URL, relays the change, records the resulting URL on
  the machine, and logs metadata (`agent server url changed`). The machine
  detail page shows the current address and a **Change server** button (offline
  disables it); the modal reports validation/probe errors and the reconnect
  message.
- **Reporting:** agents include `server_url` in `register`; the server persists
  it on the machine and exposes it as `server_url` in machine views. The agent
  writes the same endpoint into its local `status.json` (`-status`).
- **URL rules:** share `ResolveAgentURL`: accept `http(s)://` and `ws(s)://`;
  convert `http`→`ws`/`https`→`wss`; add `/agent/ws` when the path is empty or
  `/`; reject missing host, credentials, query, fragment and other schemes.

## Consequences

- Switching between the LAN URL and a tunnel URL of the same Roost server works
  from the dashboard and survives agent restarts.
- The target server must accept the machine token; switching to another Roost
  server therefore requires the same token (or a different method to move the
  machine). Changing URLs sends the token only to the operator-chosen target,
  so the action is operator/admin-level and logged.
- A persisted override can strand an agent if the chosen URL later stops
  working or is changed to a different server without a matching token. Local
  recovery is to edit or delete `server-url.json` and restart the agent;
  `roost-agent -status` shows the last endpoint the agent used.
- `/agent/probe` is reachable without browser auth but requires a valid random
  256-bit machine token, matching the existing `/agent/ws` authentication
  boundary; it does not expose machine metadata. Responses carry
  `Cache-Control: no-store` and `Vary: Authorization` so a proxy cannot cache
  one token's result for another.

## Alternatives considered

- **Health-only probe (`/healthz`)** — proves the server software is present but
  not that the machine token is accepted; rejected.
- **WebSocket probe** — would register/replace the live connection and
  interrupt the pending response; rejected.
- **In-memory only setting** — reverts on service/agent restart; rejected.
- **CLI-only change** — requires direct machine access the dashboard feature is
  meant to avoid.
