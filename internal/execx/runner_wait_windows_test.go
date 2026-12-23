//go:build windows

package execx_test

import (
	"fmt"
	"syscall"
	"time"
)

func waitProcessExited(pid int, timeout time.Duration) error {
	const (
		synchronize             = 0x00100000
		processQueryLimitedInfo = 0x1000
	)
	h, err := syscall.OpenProcess(synchronize|processQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		// Process no longer exists / already exited and reaped.
		return nil
	}
	defer syscall.CloseHandle(h)

	event, waitErr := syscall.WaitForSingleObject(h, uint32(timeout/time.Millisecond))
	if waitErr != nil {
		return fmt.Errorf("WaitForSingleObject failed: %w", waitErr)
	}
	if event != syscall.WAIT_OBJECT_0 {
		return fmt.Errorf("process %d still active after %s (wait event=%d)", pid, timeout, event)
	}
	return nil
}
