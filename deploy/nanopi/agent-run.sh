#!/bin/sh
set -a
. /etc/roost/agent.conf
set +a
exec /opt/roost/agent/roost-agent -heartbeat 10s -metrics 30s
