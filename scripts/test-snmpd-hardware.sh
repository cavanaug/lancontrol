#!/usr/bin/env bash
set +x
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: bash scripts/test-snmpd-hardware.sh --model MODEL [--port-map MAPPING.json] [--capture FILE]
       bash scripts/test-snmpd-hardware.sh --replay CAPTURE.json
       bash scripts/test-snmpd-hardware.sh MODEL PORT NATIVE_IFINDEX ADAPTER_IFINDEX

The --model form performs the full read-only qualification and writes a
per-object JSON report. --capture saves raw data to a new private file.
The four-positional-argument form remains a single-port status check.
MODEL is TEG-3102WS, TEG-3284WS, GS324T, or GS308T. See docs/snmpd.md for the
port-map format, collection scope, and interpretation.

Export these variables for an authorized lab device:
  SNMP_HARDWARE_TEST=1
  SNMP_HARDWARE_SWITCH_HOST       switchctl management target
  SNMP_HARDWARE_NATIVE_AGENT      native Net-SNMP AGENT address
  SNMP_HARDWARE_ADAPTER_AGENT     adapter Net-SNMP AGENT address
  SNMP_HARDWARE_NATIVE_CONFIG     directory containing native snmp.conf
  SNMP_HARDWARE_ADAPTER_CONFIG    directory containing adapter snmp.conf
  SWITCHCTL_PASSWORD             switch management credential

Use private snmp.conf files with each endpoint's version and credentials.
Set SNMP_HARDWARE_SWITCH_USERNAME if the switch requires a username and
SNMP_HARDWARE_ALLOW_HTTP=1 if the verified profile needs plaintext HTTP.
Set SWITCHCTL_BIN to override dist/switchctl.
EOF
}

fail() {
  printf '%s\n' "$1" >&2
  exit 1
}

if [[ ${1-} == --help ]]; then
  usage
  exit 0
fi
if [[ ${1-} == -* ]]; then
  root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
  cd -- "$root"
  if [[ -z ${SNMP_HARDWARE_REVISION-} ]] && command -v git >/dev/null; then
    if revision=$(git rev-parse HEAD 2>/dev/null); then
      if [[ -n $(git status --porcelain) ]]; then
        revision=$revision-dirty
      fi
      export SNMP_HARDWARE_REVISION=$revision
    fi
  fi
  exec go run -mod=readonly ./internal/snmpcompare "$@"
fi
[[ ${SNMP_HARDWARE_TEST-} == 1 ]] || fail 'Hardware checks are disabled; see --help.'
if (( $# != 4 )); then
  usage >&2
  exit 2
fi
model=$1
port=$2
native_index=$3
adapter_index=$4
case "$model" in
  TEG-3102WS|TEG-3284WS|GS324T|GS308T) ;;
  *) fail 'Expected TEG-3102WS, TEG-3284WS, GS324T, or GS308T.' ;;
esac
[[ $native_index =~ ^[1-9][0-9]{0,9}$ && $adapter_index =~ ^[1-9][0-9]{0,9}$ ]] ||
  fail 'Supply positive decimal ifIndex values.'
(( native_index <= 2147483647 && adapter_index <= 2147483647 )) ||
  fail 'ifIndex values must fit in a positive Integer32.'

: "${SNMP_HARDWARE_SWITCH_HOST:?Required; see --help.}"
: "${SNMP_HARDWARE_NATIVE_AGENT:?Required; see --help.}"
: "${SNMP_HARDWARE_ADAPTER_AGENT:?Required; see --help.}"
: "${SNMP_HARDWARE_NATIVE_CONFIG:?Required; see --help.}"
: "${SNMP_HARDWARE_ADAPTER_CONFIG:?Required; see --help.}"
: "${SWITCHCTL_PASSWORD:?Export the management password; see --help.}"
[[ $SNMP_HARDWARE_NATIVE_AGENT != -* && $SNMP_HARDWARE_ADAPTER_AGENT != -* ]] ||
  fail 'SNMP agent addresses must not start with a dash.'
[[ -r "$SNMP_HARDWARE_NATIVE_CONFIG/snmp.conf" && -r "$SNMP_HARDWARE_ADAPTER_CONFIG/snmp.conf" ]] ||
  fail 'Both SNMP configuration directories must contain readable snmp.conf files.'

switchctl=${SWITCHCTL_BIN:-dist/switchctl}
for tool in "$switchctl" jq snmpget; do
  command -v "$tool" >/dev/null || fail 'Expected switchctl, jq, and snmpget.'
done
switch_args=(--verified-only --host "$SNMP_HARDWARE_SWITCH_HOST")
if [[ -n ${SNMP_HARDWARE_SWITCH_USERNAME-} ]]; then
  switch_args+=(--username "$SNMP_HARDWARE_SWITCH_USERNAME")
fi
if [[ ${SNMP_HARDWARE_ALLOW_HTTP-} == 1 ]]; then
  switch_args+=(--allow-http)
fi

device=$("$switchctl" api get /device "${switch_args[@]}" </dev/null 2>/dev/null) ||
  fail 'Could not identify the switch through the verified read API.'
jq -e --arg model "$model" '.data.model == $model' >/dev/null 2>&1 <<<"$device" ||
  fail 'The authenticated switch model does not match the selected model.'

encoded_port=$(jq -nr --arg id "$port" '$id | @uri')
status=$("$switchctl" api get "/interfaces/$encoded_port/status" "${switch_args[@]}" </dev/null 2>/dev/null) ||
  fail 'Could not read the switch interface status.'
expected=$(jq -er --arg port "$port" '
  .data | select(.port == $port) |
  [.enabled, .link_up] | select(all(.[]; type == "boolean")) |
  map(if . then 1 else 2 end) | @tsv
' 2>/dev/null <<<"$status") || fail 'The selected port must report both administrative and link status.'
read -r admin oper <<<"$expected"

snmp_read() {
  local config=$1 agent=$2 output=$3 oid=$4
  SNMPCONFPATH="$config" snmpget -m '' -r 0 -t 2 "$output" "$agent" "$oid" </dev/null 2>/dev/null
}

# Requesting ifName also queues the status read on a cold adapter.
expected_name=$(printf '%s' "$port" | LC_ALL=C od -An -v -t x1 | tr -d '[:space:]')
adapter_name=
for attempt in 1 2 3 4 5; do
  if adapter_response=$(snmp_read "$SNMP_HARDWARE_ADAPTER_CONFIG" "$SNMP_HARDWARE_ADAPTER_AGENT" \
    -Ovx ".1.3.6.1.2.1.31.1.1.1.1.$adapter_index") &&
    [[ $adapter_response == 'Hex-STRING: '* ]]; then
    adapter_name=$(printf '%s' "${adapter_response#Hex-STRING: }" | tr -d '[:space:]' | tr 'A-F' 'a-f')
    break
  fi
  [[ $attempt == 5 ]] || sleep 1
done
[[ -n $expected_name && $adapter_name == "$expected_name" ]] ||
  fail 'Adapter ifName was unavailable or does not match the selected port.'

compare_status() {
  local label=$1 oid=$2 value=$3 native adapter
  native=$(snmp_read "$SNMP_HARDWARE_NATIVE_CONFIG" "$SNMP_HARDWARE_NATIVE_AGENT" -Oqve "$oid.$native_index") ||
    fail "Could not read native $label."
  adapter=$(snmp_read "$SNMP_HARDWARE_ADAPTER_CONFIG" "$SNMP_HARDWARE_ADAPTER_AGENT" -Oqve "$oid.$adapter_index") ||
    fail "Could not read adapter $label."
  [[ $native == "$value" && $adapter == "$value" ]] ||
    fail "$label differs across the three read paths or is unavailable."
}

compare_status ifAdminStatus .1.3.6.1.2.1.2.2.1.7 "$admin"
compare_status ifOperStatus .1.3.6.1.2.1.2.2.1.8 "$oper"
printf '%s: ifAdminStatus and ifOperStatus agree across all three read paths.\n' "$model"
