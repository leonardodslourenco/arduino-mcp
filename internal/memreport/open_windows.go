//go:build windows

package memreport

import "os"

func openRootRegularNoFollow(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}
