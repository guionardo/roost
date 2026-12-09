#!/bin/sh
exec /opt/roost/roost-agent \
  -server http://127.0.0.1:8080 \
  -token "$(cat /etc/roost/agent-token)" \
  -heartbeat 10s \
  -metrics 30s
