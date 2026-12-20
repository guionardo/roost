# Agent server address

An agent normally starts with `-server` (or `ROOST_SERVER`) pointing at a
Roost server URL. Operators can switch that address at runtime from the machine
detail page, for example between a LAN URL and a Cloudflare Tunnel URL for the
same server:

- LAN: `http://192.168.88.55:8080`
- Tunnel: `https://roost.guiosoft.info`

## Dashboard / API

1. Open the machine detail page. The **Agent** card shows the last endpoint the
   agent reported (`server ...`). The **Change server** action is enabled while
   the machine is online and visible to `operator`/`admin`.
2. Enter a server URL. `http(s)://` is converted to `ws(s)://` and `/agent/ws`
   is added when the path is missing; `ws(s)://` URLs are also accepted.
3. The agent first calls `GET /agent/probe` on the target with its machine token.
   Only if the target is a Roost server that accepts the token does the agent
   save the address and disconnect to reconnect there. Errors leave the current
   connection unchanged.
4. When the change succeeds, the modal reports the saved URL and the machine
   detail refreshes when the agent registers on the new endpoint.

The API form is:

```bash
curl -fsS -b cookies.txt \
  -X PUT 'http://server:8080/api/machines/<id>/server-url' \
  -H 'Content-Type: application/json' \
  --data-binary '{"url":"https://roost.guiosoft.info"}'
# {"url":"wss://roost.guiosoft.info/agent/ws","previous":"ws://192.168.88.55:8080/agent/ws"}
```

Only `operator`/`admin` sessions can call it; the machine must be online. The
change is logged as metadata (`agent server url changed`).

## Persistence and recovery

The resolved endpoint is stored in `server-url.json` next to the agent log and
status files:

- Linux: `~/.local/state/roost-agent/server-url.json` (or
  `$XDG_STATE_HOME/roost-agent/server-url.json`)
- macOS: `~/Library/Logs/Roost/server-url.json`
- Windows: `C:\ProgramData\Roost\logs\server-url.json`

The file is mode `0600`, written atomically, and overrides `-server` /
`ROOST_SERVER` on the next agent start. `roost-agent -status` prints the current
endpoint from `status.json`.

If the chosen URL becomes unreachable or points at a server that later rejects
the token, restore direct access on the host by removing or editing
`server-url.json` (or restarting with the desired `-server` after deleting the
file). The old server marks the machine offline while it is connected
elsewhere; its stored `server_url` records the last address set.

## Security notes

- `GET /agent/probe` does not upgrade a WebSocket or register the agent; it only
  checks the bearer machine token (`200 {"status":"ok"}`, otherwise `401`).
- Changing the server address sends the machine token to the URL you enter.
  Only point it at a Roost server you control (for example the same server's
  tunnel URL).
- Remote switching requires `operator`/`admin` because it controls agent
  connectivity and sends the machine token to the target; viewers are read-only.
