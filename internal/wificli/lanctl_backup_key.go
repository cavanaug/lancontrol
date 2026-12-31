package wificli

import (
	"fmt"
	"io"
	"slices"
)

// LanBackupKey handles the shared executable's local backup-key command.
func LanBackupKey(args []string, out, stderr io.Writer) int {
	if !slices.Equal(args, []string{"generate"}) {
		fmt.Fprintln(stderr, "lanctl: usage: lanctl backup-key generate")
		return 1
	}
	if err := generateBackupKey(out); err != nil {
		fmt.Fprintln(stderr, "lanctl:", err)
		return 1
	}
	return 0
}
