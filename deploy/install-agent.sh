#!/bin/sh
# One-command Roost agent installer for Linux (systemd) and macOS (launchd).
set -eu

SERVER=${ROOST_SERVER:-}
TOKEN=${ROOST_TOKEN:-}
BINARY=${ROOST_BINARY:-}
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: install-agent.sh --server URL --token TOKEN [options]

  --server URL   Roost server base URL (http:// or https://)
  --token TOKEN  Machine token from the dashboard
  --binary PATH  Install a local binary instead of downloading
  --dry-run      Print what would happen, change nothing
  -h, --help     Show this help

Downloads the agent from <server>/download/agent/<os>/<arch>.
Environment: ROOST_SERVER, ROOST_TOKEN, ROOST_BINARY
EOF
}

need_value() {
  [ "$#" -ge 2 ] || { echo "missing value for $1" >&2; exit 2; }
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --server) need_value "$@"; SERVER=$2; shift 2 ;;
    --token) need_value "$@"; TOKEN=$2; shift 2 ;;
    --binary) need_value "$@"; BINARY=$2; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[ -n "$SERVER" ] || { echo "--server is required" >&2; exit 2; }
[ -n "$TOKEN" ] || { echo "--token is required" >&2; exit 2; }
printf '%s' "$SERVER" | grep -Eq '^https?://[A-Za-z0-9._:/-]+$' || {
  echo "invalid server URL" >&2
  exit 2
}
printf '%s' "$TOKEN" | grep -Eq '^[A-Za-z0-9_-]+$' || {
  echo "invalid machine token" >&2
  exit 2
}

OS=$(uname -s)
ARCH=$(uname -m)
case "$OS" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) echo "unsupported OS: $OS" >&2; exit 1 ;;
esac
case "$ARCH" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  armv7l|armv7) arch=armv7 ;;
  *) echo "unsupported architecture: $ARCH" >&2; exit 1 ;;
esac
if [ "$os" = darwin ] && [ "$arch" = armv7 ]; then
  echo "unsupported macOS architecture: $arch" >&2
  exit 1
fi

TMP=
cleanup() { [ -n "$TMP" ] && rm -f "$TMP"; }
trap cleanup EXIT

if [ -n "$BINARY" ]; then
  [ -f "$BINARY" ] || { echo "binary not found: $BINARY" >&2; exit 1; }
  SRC=$BINARY
else
  URL="${SERVER%/}/download/agent/${os}/${arch}"
  echo "downloading ${URL}"
  if [ "$DRY_RUN" = 1 ]; then
    SRC="(download ${os}/${arch})"
  else
    TMP=$(mktemp)
    curl -fsSL "$URL" -o "$TMP"
    chmod 0755 "$TMP"
    SRC=$TMP
  fi
fi

echo "server:  ${SERVER}"
echo "platform: ${os}/${arch}"

if [ "$DRY_RUN" = 1 ]; then
  echo "dry run: would install ${SRC} and start roost-agent"
  exit 0
fi

if [ "$os" = linux ]; then
  [ "$(id -u)" = 0 ] || { echo "run as root, e.g. sudo sh $0 ..." >&2; exit 1; }
  if ! id -u roost-agent >/dev/null 2>&1; then
    useradd --system --no-create-home --home-dir /var/lib/roost-agent --shell /bin/sh roost-agent
  fi
  install -d -o roost-agent -g roost-agent -m 0700 /var/lib/roost-agent
  install -d -o roost-agent -g roost-agent -m 0755 /usr/local/lib/roost-agent
  install -m 0755 -o roost-agent -g roost-agent "$SRC" /usr/local/lib/roost-agent/roost-agent
  install -d -o root -g roost-agent -m 0750 /etc/roost
  chown root:roost-agent /etc/roost
  chmod 0750 /etc/roost
  umask 077
  printf 'ROOST_SERVER=%s\nROOST_TOKEN=%s\n' "$SERVER" "$TOKEN" > /etc/roost/agent.conf
  chown roost-agent:roost-agent /etc/roost/agent.conf
  chmod 0600 /etc/roost/agent.conf
  cat > /usr/local/lib/roost-agent/agent-run.sh <<'EOF'
#!/bin/sh
set -a
. /etc/roost/agent.conf
set +a
exec /usr/local/lib/roost-agent/roost-agent -heartbeat 10s -metrics 30s
EOF
  chown roost-agent:roost-agent /usr/local/lib/roost-agent/agent-run.sh
  chmod 0700 /usr/local/lib/roost-agent/agent-run.sh
  cat > /etc/systemd/system/roost-agent.service <<'EOF'
[Unit]
Description=Roost agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=roost-agent
Group=roost-agent
WorkingDirectory=/var/lib/roost-agent
ExecStart=/usr/local/lib/roost-agent/agent-run.sh
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=full
ReadWritePaths=/usr/local/lib/roost-agent

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable --now roost-agent
  echo "installed and started roost-agent (systemd, user roost-agent)"
else
  BIN_DIR="$HOME/.local/bin"
  APP_DIR="$HOME/Library/Application Support/Roost"
  PLIST="$HOME/Library/LaunchAgents/com.guionardo.roost-agent.plist"
  install -d -m 0755 "$BIN_DIR" "$APP_DIR" "$HOME/Library/LaunchAgents"
  install -m 0755 "$SRC" "$BIN_DIR/roost-agent"
  umask 077
  printf 'ROOST_SERVER=%s\nROOST_TOKEN=%s\n' "$SERVER" "$TOKEN" > "$APP_DIR/agent.conf"
  cat > "$APP_DIR/agent-run.sh" <<'EOF'
#!/bin/sh
set -a
. "$HOME/Library/Application Support/Roost/agent.conf"
set +a
exec "$HOME/.local/bin/roost-agent" -heartbeat 10s -metrics 30s
EOF
  chmod 0700 "$APP_DIR/agent-run.sh"
  cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.guionardo.roost-agent</string>
  <key>ProgramArguments</key>
  <array><string>/bin/sh</string><string>$APP_DIR/agent-run.sh</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
</dict>
</plist>
EOF
  launchctl unload "$PLIST" >/dev/null 2>&1 || true
  launchctl load "$PLIST"
  echo "installed and started roost-agent (launchd)"
fi
