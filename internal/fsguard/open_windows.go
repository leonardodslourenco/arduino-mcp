//go:build windows

package fsguard

import "os"

// OpenRootRegularNoFollow opens name within root read-only. Callers must still
// pair it with root.Lstat and os.SameFile checks for symlink/reparse resistance.
func OpenRootRegularNoFollow(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}
