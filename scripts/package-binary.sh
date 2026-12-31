#!/usr/bin/env bash
set -euo pipefail

if (( $# < 2 || $# > 3 )); then
  printf 'Usage: %s BINARY ARCHIVE [lanctl|lanctl-snmpd]\n' "$0" >&2
  exit 1
fi

binary=$1
archive=$2
name=${3-${binary##*/}}
case "$name" in
  lanctl|lanctl-snmpd) ;;
  *)
    printf 'Invalid executable name: %s (expected lanctl or lanctl-snmpd)\n' "$name" >&2
    exit 1
    ;;
esac

snmpd_license=third_party/gosnmpserver/LICENSE
if [[ $name == lanctl-snmpd && ! -s $snmpd_license ]]; then
  printf 'Missing GoSNMPServer license: %s\n' "$snmpd_license" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

cp "$binary" "$work/$name"
cp LICENSE "$work/"
files=("$name" LICENSE THIRD-PARTY-NOTICES.txt)
if [[ $name == lanctl-snmpd ]]; then
  mkdir -p "$work/third_party/gosnmpserver"
  cp "$snmpd_license" "$work/$snmpd_license"
fi
go mod vendor -o "$work/vendor"
(
  cd "$work"
  {
    find vendor -type f \( -iname 'license*' -o -iname 'licence*' -o -iname 'copying*' \
      -o -iname 'notice*' -o -iname 'patents*' \) -print
    if [[ $name == lanctl-snmpd ]]; then
      printf '%s\n' "$snmpd_license"
    fi
  } |
    LC_ALL=C sort |
    while IFS= read -r notice; do
      printf '\n--- %s ---\n\n' "$notice"
      cat "$notice"
      printf '\n'
    done > THIRD-PARTY-NOTICES.txt
  test -s THIRD-PARTY-NOTICES.txt
  if command -v sha256sum >/dev/null; then
    sha256sum "${files[@]}" > SHA256SUMS
  else
    shasum -a 256 "${files[@]}" > SHA256SUMS
  fi
)
tar -C "$work" -czf "$archive" "${files[@]}" SHA256SUMS
