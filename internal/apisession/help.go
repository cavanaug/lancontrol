package apisession

import "fmt"

// Example shows how to inspect a preview and commit it in the same process.
func Example(command, host, stage string) string {
	return fmt.Sprintf(`
Session example (Bash with jq; replace the host and staged change):
  (
    coproc DEVICE_API { %s api session --host %s; }
    exec {to_device}>&"${DEVICE_API[1]}" {from_device}<&"${DEVICE_API[0]}" || exit 1
    request() {
      printf '%%s\n' "$1" >&"$to_device" &&
        IFS= read -r reply <&"$from_device" &&
        printf '%%s\n' "$reply" &&
        jq -e '.error == null and .data != null' <<<"$reply" >/dev/null
    }
    status=0
    if request '%s' &&
       request '{"op":"preview"}' &&
       preview_id=$(jq -e '.data.preview_id' <<<"$reply"); then
      if read -r -p 'Review the preview above. Type commit to apply: ' answer &&
         [[ $answer == commit ]]; then
        request "$(printf '{"op":"commit","preview_id":%%s}' "$preview_id")" || status=1
      fi
    else
      status=1
    fi
    request '{"op":"exit"}' || status=1
    exit "$status"
  )

A commit can partially apply. Exit discards only pending changes; it does
not undo writes. A successful commit keeps the session open. The example
returns status 1 if any request fails, even if the final exit succeeds.
`, command, host, stage)
}
