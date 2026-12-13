#!/usr/bin/env bash
set -euo pipefail

binary=$1
archive=$2
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

cp "$binary" "$work/switchctl"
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
    sha256sum switchctl LICENSE THIRD-PARTY-NOTICES.txt > SHA256SUMS
  else
    shasum -a 256 switchctl LICENSE THIRD-PARTY-NOTICES.txt > SHA256SUMS
  fi
)
tar -C "$work" -czf "$archive" switchctl LICENSE THIRD-PARTY-NOTICES.txt SHA256SUMS
