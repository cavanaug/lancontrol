#!/usr/bin/env bash
set -euo pipefail

if (( $# < 2 || $# > 3 )); then
  printf 'Usage: %s BINARY ARCHIVE [switchctl|wifictl]\n' "$0" >&2
  exit 1
fi

binary=$1
archive=$2
name=${3-switchctl}
case "$name" in
  switchctl|wifictl) ;;
  *)
    printf 'Invalid executable name: %s (expected switchctl or wifictl)\n' "$name" >&2
    exit 1
    ;;
esac
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

cp "$binary" "$work/$name"
cp LICENSE "$work/"
go mod vendor -o "$work/vendor"
(
  cd "$work"
  find vendor -type f \( -iname 'license*' -o -iname 'licence*' -o -iname 'copying*' \
    -o -iname 'notice*' -o -iname 'patents*' \) -print |
    LC_ALL=C sort |
    while IFS= read -r notice; do
      printf '\n--- %s ---\n\n' "$notice"
      cat "$notice"
      printf '\n'
    done > THIRD-PARTY-NOTICES.txt
  test -s THIRD-PARTY-NOTICES.txt
  if command -v sha256sum >/dev/null; then
    sha256sum "$name" LICENSE THIRD-PARTY-NOTICES.txt > SHA256SUMS
  else
    shasum -a 256 "$name" LICENSE THIRD-PARTY-NOTICES.txt > SHA256SUMS
  fi
)
tar -C "$work" -czf "$archive" "$name" LICENSE THIRD-PARTY-NOTICES.txt SHA256SUMS
