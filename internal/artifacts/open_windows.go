//go:build windows

package artifacts

import "os"

func openRootRegularNoFollow(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}

func openRootRegularNonBlock(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}
