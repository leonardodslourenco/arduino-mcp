//go:build windows

package artifacts

import "os"

func openRootRegularNonBlock(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}
