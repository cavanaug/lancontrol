#!/usr/bin/env bash
set -euo pipefail

if (( $# < 2 )); then
  printf 'usage: %s OUTPUT_DIRECTORY HOST [HOST ...]\n' "$0" >&2
  exit 2
fi

umask 077
output=$1
shift
mkdir -p "$output"
for host in "$@"; do
  sample=$(mktemp -d "$output/sample.XXXXXX")
  printf '%s\n' "$host" > "$sample/observer"
  for operation in device radios clients neighbors survey; do
    if ! lanctl api get "/$operation" --schema wireless-v1 --host "$host" </dev/null > "$sample/$operation.json"; then
      printf 'read failed for %s (%s); see %s\n' "$host" "$operation" "$sample/$operation.json" >&2
    fi
  done
done
