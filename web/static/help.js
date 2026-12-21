// Dashboard troubleshooting content. Rendered without innerHTML by app.js.
export const helpSections = [
  {
    slug: "quick",
    title: "Quick checks",
    summary: "Start here when a machine is offline or a feature is missing or disabled.",
    blocks: [
      {
        type: "p",
        text: "Most dashboard problems start with the agent being offline or with a feature that is disabled per machine. Check these first:",
      },
      {
        type: "list",
        items: [
          "**Offline:** confirm the host is powered and networked and the `roost-agent` service or scheduled task is running. Offline machines show `—` for CPU, memory, and storage, `unknown` activity, and only `last_seen`; on the host run `roost-agent -status`.",
          "**Action disabled:** terminal and file transfer are opt-in per machine. Only `operator` and `admin` can manage machines; `viewer` is read-only.",
          "**Permission or missing tool:** the agent runs as its service account and never elevates. See Terminal, File transfer, and SMART storage below.",
          "**Connection changed:** if you changed the agent server URL, see Server address & tunnel for probe checks and local recovery.",
        ],
      },
      {
        type: "code",
        label: "Local diagnostics (no token or network required)",
        text: "roost-agent -status",
      },
      {
        type: "p",
        text: "The command reads `status.json` beside the agent log and prints the version, server/channel, connection state, last error, idle state, foreground application (when available), SMART state, and update result. A missing or stale file means the agent is not running or uses a different log path.",
      },
      {
        type: "callout",
        text: "Activity uses idle time (`active` under 5 minutes, `inactive` otherwise, `unknown` when unavailable). The foreground application name is shown when the OS/session exposes it (X11 on Linux, launch services on macOS, the interactive helper on Windows) and never includes window titles; Wayland/headless/RDP may leave it empty.",
      },
      {
        type: "table",
        headers: ["OS", "Agent log and status directory"],
        rows: [
          ["Linux", "`~/.local/state/roost-agent/` (`/var/lib/roost-agent/.local/state/roost-agent/` for the hardened fallback account)"],
          ["macOS", "`~/Library/Logs/Roost/`"],
          ["Windows", "`C:\\ProgramData\\Roost\\logs\\`"],
        ],
      },
      {
        type: "callout",
        text: "Never paste a machine token into logs or tickets. If a token is exposed, use **Regenerate token** on the machine page; the agent is disconnected and must be reconfigured with the new token.",
      },
    ],
  },
  {
    slug: "agents",
    title: "Agent install & connectivity",
    summary: "Create a machine token, install the agent, read logs, and handle updates.",
    blocks: [
      {
        type: "p",
        text: "Common agent setup steps and where to look when a machine does not come online:",
      },
      {
        type: "steps",
        items: [
          "Open **Machines → Add machine**, name the machine, and copy the one-time token.",
          "Run the install command shown in the token dialog on the target host. Linux and macOS use `/download/install-agent.sh`; Windows uses `/download/install-agent.ps1` from an elevated PowerShell.",
          "After the machine appears online, enable per-machine features (terminal, file transfer) on its detail page. The token is only shown once; the installer stores it on the host.",
        ],
      },
      {
        type: "code",
        label: "Linux (sudo)",
        text: "curl -fsSL http://<server>:8080/download/install-agent.sh | sudo sh -s -- --server http://<server>:8080 --token <token>",
      },
      {
        type: "code",
        label: "macOS",
        text: "curl -fsSL http://<server>:8080/download/install-agent.sh | sh -s -- --server http://<server>:8080 --token <token>",
      },
      {
        type: "code",
        label: "Windows (Administrator)",
        text: "irm http://<server>:8080/download/install-agent.ps1 -OutFile $env:TEMP\\install-agent.ps1\n& $env:TEMP\\install-agent.ps1 -Server http://<server>:8080 -Token <token>",
      },
      {
        type: "list",
        items: [
          "Use the HTTPS public URL when installing over Cloudflare Tunnel. Existing Linux/macOS installs read `/etc/roost/agent.conf` or `~/Library/Application Support/Roost/agent.conf`; Windows stores the token in `C:\\ProgramData\\Roost\\agent-token`.",
          "**Server URL:** `-server` / `ROOST_SERVER` is the startup default; a persisted `server-url.json` (from **Change server**) overrides it on restart.",
          "**Update channel:** `--channel` / `-Channel` or `ROOST_UPDATE_CHANNEL` selects `stable` or `beta`. Use **Check update** on a machine page or **Check updates** on the list; failed or outdated updates appear on the machine card.",
          "**Logs:** **Load logs** fetches a tail on demand from the agent; events include connection, update, command, terminal, and error metadata, never tokens or terminal/file contents.",
          "**Old Windows agents:** agents older than the self-updating build need one installer run before automatic updates work. See Windows agent account & signing for code-signing/Device Guard blocks.",
        ],
      },
      {
        type: "callout",
        text: "If a regenerated token disconnects a machine, update the token in the host's agent configuration (re-run the installer with the new token) before expecting it to reconnect.",
      },
    ],
  },
  {
    slug: "terminal",
    title: "Terminal",
    summary: "Enable terminal access, resume sessions, and diagnose permission or platform issues.",
    blocks: [
      {
        type: "p",
        text: "Terminal access is disabled per machine by default and runs as the agent's service account; Roost does not elevate it.",
      },
      {
        type: "list",
        items: [
          "**Enable:** on the machine detail page click **Allow terminal** (`operator`/`admin`). `viewer` is read-only. Disabling prevents new sessions but does not close an already-open session.",
          "**One session per machine:** an existing session shows **Terminal busy** or **Resume terminal**. A browser drop or page refresh keeps the PTY for a 2-minute grace window with up to 128 KiB of replay; maintenance, JWT expiry, agent disconnect, or grace expiry ends it.",
          "**Close explicitly:** use **Close** in the terminal modal or **Close** on the detail page to terminate the session. Closing a browser tab can resume instead of killing the shell.",
          "**Linux/macOS:** the terminal uses a PTY and runs the shell available to the service user. Existing-user installs keep that user's home and sudo rights; the hardened `roost-agent` fallback cannot sudo.",
          "**Windows:** ConPTY requires Windows 10 1809+. The shell starts from `%COMSPEC%` (normally PowerShell or cmd), using the agent task account. The executable must be allowed by Device Guard/AppLocker/Smart App Control; see Windows agent account & signing.",
          "**Permissions:** file access, `sudo`, and installed tools are whatever the service account has. A dedicated Windows account or hardened Linux fallback will not see the personal profile of whoever installed the agent.",
        ],
      },
      {
        type: "callout",
        text: "If **Open terminal** is unavailable, check that the machine is online, terminal access is enabled for that machine, and you are signed in as operator/admin. If the shell exits immediately, verify the service account has a usable shell and the Windows ConPTY/signing policy allows the agent.",
      },
    ],
  },
  {
    slug: "files",
    title: "File transfer",
    summary: "Allowed roots, upload/download behavior, limits, and common error codes.",
    blocks: [
      {
        type: "p",
        text: "File transfer is opt-in per machine and has no default roots. It uses the agent's service-account permissions and never stages files on the server disk.",
      },
      {
        type: "steps",
        items: [
          "Configure at least one root. On an online machine page click **Configure transfer roots** and enter one existing absolute directory per line, or use `roost-agent transfer-roots add /srv/data` on the host. The roots editor is also available in the Files modal.",
          "Click **Allow file transfer** on the machine page. The action becomes **Browse files** when enabled.",
          "Open a root and directory, then upload or download. **Overwrite** is off by default; uploads write a temporary file and commit only after server and agent SHA-256/size verification. Downloads are verified against `X-Roost-SHA256` before saving; a mismatch saves nothing.",
        ],
      },
      {
        type: "p",
        text: "Effective roots combine read-only bootstrap roots (`-transfer-root` / `ROOST_TRANSFER_ROOTS`) with editable roots stored in `transfer-roots.json` next to the agent log/status. Editable roots are picked up live on the next operation, are capped at 32, and must be existing absolute paths on the target host. `-transfer-max-bytes` / `ROOST_TRANSFER_MAX_BYTES` defaults to 100 MiB; only one transfer per machine and four server-wide are allowed at once.",
      },
      {
        type: "table",
        headers: ["Symptom / code", "What to do"],
        rows: [
          ["`outside_roots` or no roots configured", "Configure an existing absolute root and make sure the requested path is inside an effective root."],
          ["`permission` / 403", "The agent service account cannot read or write that path. Adjust OS permissions or choose a directory it can access."],
          ["`exists` / 409", "The destination already exists. Enable **Overwrite** explicitly or choose a different name."],
          ["`too_large` / 413", "Raise `-transfer-max-bytes` on the agent and restart it, or choose a smaller file."],
          ["`busy` / 429", "Another transfer is active on this machine or four are active server-wide. Wait or cancel the active transfer."],
          ["`checksum mismatch`", "The transfer was corrupted or canceled; nothing was committed or saved. Retry."],
          ["Disabled / 403", "Click **Allow file transfer** on the machine page (operator/admin only)."],
          ["Machine offline / 503", "Bring the agent online. Transfers do not resume after reconnect or server restart."],
        ],
      },
      {
        type: "p",
        text: "Uploads create a temporary `.roost-upload-*.tmp` file (mode 0600) in the destination directory and remove it on error, cancellation, overwrite-off conflict, checksum mismatch, or disconnect. Cancel from the modal, or disabling transfer/maintenance/JWT expiry/agent reset cancels active transfers. Logs record metadata only, not file contents.",
      },
      {
        type: "callout",
        text: "Remotely adding a root grants the agent account access inside that directory. Only operator/admin can change roots, and the change is logged as metadata (`file transfer roots changed`). Review paths before saving.",
      },
    ],
  },
  {
    slug: "smart",
    title: "SMART storage",
    summary: "smartctl requirements, permissions, states, and remediation per OS.",
    blocks: [
      {
        type: "p",
        text: "Roost reports SMART health using an existing `smartctl` from smartmontools 7.0+; it never installs or bundles smartmontools. The agent polls read-only in the background every 30 minutes by default and caches the latest report.",
      },
      {
        type: "table",
        headers: ["Flag / environment", "Default", "Meaning"],
        rows: [
          ["`-smartctl` / `ROOST_SMARTCTL`", "smartctl on PATH", "Path or name of the smartctl 7.0+ binary."],
          ["`-smart-interval` / `ROOST_SMART_INTERVAL`", "30m", "Poll interval. `0` disables SMART polling; invalid or negative values exit the agent with code 2."],
        ],
      },
      {
        type: "table",
        headers: ["OS", "Install", "Device access"],
        rows: [
          ["Linux", "Install the distribution's `smartmontools` 7.0+ package.", "The agent is non-root. Grant read-only access to the device paths (for example udev/group permissions), or point `-smartctl` at a sudoers-allowed wrapper."],
          ["Windows", "Install smartmontools for Windows and add `smartctl.exe` to `PATH`, or pass `-smartctl` with the full path.", "Reading physical drives needs administrator/device access. A limited-token task reports `permission_denied`; use sufficient privileges or a privileged `-smartctl` wrapper."],
          ["macOS", "`brew install smartmontools` (7.0+) and ensure it is on `PATH` or pass `-smartctl`.", "The agent needs read access to the disk devices or sufficient privileges."],
        ],
      },
      {
        type: "list",
        items: [
          "**`ok`:** drives are listed with health (`passed`/`failed`/`unknown`), temperature, wear, and reallocated sectors. Partial drive errors appear in the message and drive tooltip.",
          "**`missing_tool`:** `smartctl` is missing, too old, or lacks `-j` JSON support. Install smartmontools 7.0+ or set `-smartctl`.",
          "**`permission_denied`:** the agent account cannot read the device. Fix the per-OS permissions above or provide a privileged wrapper.",
          "**`error` / `disabled` / unknown:** check the message/tooltip, agent log, and `roost-agent -status`; an older agent or disabled polling shows no SMART report.",
          "**Where to look:** the **SMART drives** card on the machine page, **Agent log**, `roost-agent -status`, and Prometheus `roost_smart_*` gauges.",
        ],
      },
      {
        type: "code",
        label: "Verify smartctl as the agent account",
        text: "smartctl --scan -j\nsmartctl -j -a /dev/sdX",
      },
      {
        type: "callout",
        text: "A SMART callout's **Fix:** text describes the required action. After changing smartmontools, permissions, or flags, restart the agent if you changed flags; the next poll updates the card and logs a state transition.",
      },
    ],
  },
  {
    slug: "server-url",
    title: "Server address & tunnel",
    summary: "Switch an agent between LAN and Cloudflare Tunnel URLs and recover a stranded agent.",
    blocks: [
      {
        type: "p",
        text: "Operators and admins can switch an online agent's server address from the machine detail page, for example between a LAN URL and a Cloudflare Tunnel URL for the same Roost server.",
      },
      {
        type: "steps",
        items: [
          "Check the **Agent** card's `server ...` line, then click **Change server**.",
          "Enter a URL. `http(s)://` is converted to `ws(s)://` and `/agent/ws` is added when the path is missing; full `ws(s)://` URLs are accepted. Use the same Roost server's LAN or tunnel address.",
          "Click **Save and reconnect**. The agent calls `GET /agent/probe` on the target with its machine token; it saves the address only if the target is a Roost server that accepts the token, then disconnects and reconnects there.",
        ],
      },
      {
        type: "list",
        items: [
          "Invalid URLs, unreachable targets, or a rejected token return an error and leave the current connection and saved address untouched.",
          "The resolved endpoint is stored in `server-url.json` next to the agent log/status (mode 0600) and overrides `-server` / `ROOST_SERVER` on later starts. `roost-agent -status` prints the current endpoint.",
          "Path: Linux `~/.local/state/roost-agent/server-url.json` (or `$XDG_STATE_HOME/roost-agent/server-url.json`), macOS `~/Library/Logs/Roost/server-url.json`, Windows `C:\\ProgramData\\Roost\\logs\\server-url.json`.",
          "The change is logged as metadata (`agent server url changed`) and requires operator/admin because the machine token is sent to the target URL.",
        ],
      },
      {
        type: "callout",
        text: "Recovery: if an agent cannot reach its saved URL (or points at another server that rejects the token), remove or edit `server-url.json` on the host and restart the agent. The old server may show the machine offline while keeping the last stored `server_url`.",
      },
    ],
  },
  {
    slug: "windows",
    title: "Windows agent account & signing",
    summary: "Dedicated non-admin account options, ACLs, idle helper, and Device Guard signing.",
    blocks: [
      {
        type: "p",
        text: "The Windows installer defaults to running `RoostAgent` as the installing user at startup with `LogonType S4U` and a limited token (not `SYSTEM`). It warns if that account is in Administrators. For isolation, install with a dedicated non-admin account:",
      },
      {
        type: "code",
        label: "Dedicated local account (roost-agent)",
        text: "& $env:TEMP\\install-agent.ps1 -Server http://<server>:8080 -Token <token> -CreateUser\n# or reuse an existing non-admin account:\n& $env:TEMP\\install-agent.ps1 -Server http://<server>:8080 -Token <token> -User 'DOMAIN\\account'",
      },
      {
        type: "list",
        items: [
          "`-CreateUser` creates/reuses local `roost-agent` with a random, unreported password that the S4U task does not need (use `-CreateUser -User NAME` for another local name). Explicit accounts in the local Administrators group are rejected.",
          "The installer grants the account `SeBatchLogonRight` for S4U, resets ACLs on `C:\\ProgramData\\Roost\\agent` and `logs`, and makes `agent-token` readable only by the agent account, `SYSTEM`, and Administrators. Re-running with a different account resets the managed ACLs.",
          "`RoostAgentIdle` remains in the installing user's interactive logon session because console idle input is session-specific; it is granted access to `logs\\idle` and the idle helper executable.",
          "With a dedicated account, terminal, file-transfer roots, process visibility, and SMART access all run as that account. Grant it permissions on roots/drives you want to manage; `smartctl` may still report `permission_denied` without device access.",
        ],
      },
      {
        type: "p",
        text: "**Signing / Device Guard:** the Ed25519 manifest signature only protects Roost self-updates. Device Guard/WDAC, AppLocker, or Smart App Control can block an unsigned `roost-agent_windows_amd64.exe` even when the update manifest is valid. Use Authenticode signing in the release workflow when a certificate is configured, or add a trusted publisher/hash/path exception to the host policy.",
      },
      {
        type: "code",
        label: "PowerShell: recent code-integrity blocks",
        text: "Get-WinEvent -LogName \"Microsoft-Windows-CodeIntegrity/Operational\" -MaxEvents 50 |\n  Where-Object { $_.Id -in 3033,3076,3077,3082 } |\n  Format-List TimeCreated,Id,Message",
      },
      {
        type: "callout",
        text: "If the scheduled task reports running but no `roost-agent.exe` process exists, check the wrapper/agent log and code-integrity events. Device Guard blocking the binary is a policy/signing issue, not a task registration issue (check the agent log and `roost-agent -status`).",
      },
    ],
  },
  {
    slug: "auth",
    title: "Sign-in, roles & maintenance",
    summary: "Local vs OIDC login, role permissions, sessions, and maintenance mode.",
    blocks: [
      {
        type: "table",
        headers: ["Role", "Access"],
        rows: [
          ["`admin`", "Full control, including maintenance mode and local password changes."],
          ["`operator`", "Control machines: terminal, file transfer/roots, server URL, update checks, machine management."],
          ["`viewer`", "Read-only machine list/detail, processes, and logs; cannot open terminal or change machine settings."],
        ],
      },
      {
        type: "list",
        items: [
          "**Modes:** the server uses one explicit auth mode at startup. `local` is a single admin username/password from `control.json`; `oidc` signs in through the configured provider (for example Keycloak). Modes are not mixed.",
          "**OIDC denied with 403:** the identity provider did not return a mapped `admin`, `operator`, or `viewer` role. Check the provider's role claims and the server's role claim mapping in `deploy/README.md`.",
          "**Sessions:** the browser session cookie lasts 12 hours; when it expires you are returned to sign-in. Local password changes rotate the signing secret and sign out every session.",
          "**Maintenance mode:** admins can enable it from the header. Non-admin requests receive `503 maintenance mode`, open live/terminal WebSockets are closed, and terminals/files stop for non-admins; admins remain usable. Disable it to restore access.",
          "**Sign-in throttling:** failed local logins and OIDC attempts are limited to 5 per minute per client IP, persisted across restarts. Behind Cloudflare Tunnel, the server must run with `-trust-proxy` to see client IPs and mark cookies `Secure`.",
        ],
      },
      {
        type: "callout",
        text: "For a non-admin seeing the maintenance page, wait for an administrator to disable maintenance mode. For server configuration (OIDC issuer/client, Cloudflare Tunnel, service units), see `deploy/README.md` in the repository.",
      },
    ],
  },
];
