//go:build !windows

package execx_test

import (
	"errors"
	"fmt"
	"syscall"
	"time"
)

func waitProcessExited(pid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("process %d still alive after %s (kill(0)=%v)", pid, timeout, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
