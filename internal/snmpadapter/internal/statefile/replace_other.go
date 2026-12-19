//go:build !windows

package statefile

import "os"

// Replace renames a synced temporary file over a destination in the same
// directory. The caller must sync the directory after the rename.
func Replace(temp, path string) error { return os.Rename(temp, path) }
