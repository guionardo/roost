#!/bin/sh
set -eu

exe=${1:?usage: sign-windows.sh <exe>}
: "${WINDOWS_CERT_PFX:?WINDOWS_CERT_PFX is required}"
: "${WINDOWS_CERT_PASSWORD:?WINDOWS_CERT_PASSWORD is required}"
command -v osslsigncode >/dev/null 2>&1 || {
  echo "osslsigncode is required" >&2
  exit 1
}

signed="${exe}.signed"
osslsigncode sign \
  -h sha256 \
  -pkcs12 "$WINDOWS_CERT_PFX" \
  -pass "$WINDOWS_CERT_PASSWORD" \
  -n "Roost Agent" \
  -t "${WINDOWS_TIMESTAMP_URL:-http://timestamp.digicert.com}" \
  -in "$exe" -out "$signed"
mv "$signed" "$exe"
osslsigncode verify -in "$exe"
