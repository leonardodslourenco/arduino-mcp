//go:build !windows

package fsguard

import (
	"os"
	"syscall"
)

// OpenRootRegularNoFollow opens name within root read-only without following
// symlinks or blocking on special files such as FIFOs.
func OpenRootRegularNoFollow(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
