//go:build windows

package serialmon

import (
	"errors"
	"fmt"
	"syscall"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

const (
	winErrFileNotFound     syscall.Errno = 2
	winErrPathNotFound     syscall.Errno = 3
	winErrAccessDenied     syscall.Errno = 5
	winErrSharingViolation syscall.Errno = 32
	winErrBusy             syscall.Errno = 170
)

func classifyOSError(port string, err error) (domain.ErrorCode, string, bool) {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return "", "", false
	}
	p := displayPort(port)
	switch errno {
	case winErrAccessDenied:
		return domain.ErrPortAccessDenied, fmt.Sprintf("access denied opening %s (WinError 5)", p), true
	case winErrSharingViolation:
		return domain.ErrPortAccessDenied, fmt.Sprintf("sharing violation on %s (WinError 32)", p), true
	case winErrBusy:
		return domain.ErrPortAccessDenied, fmt.Sprintf("serial port %s is busy (WinError 170)", p), true
	case winErrFileNotFound, winErrPathNotFound:
		return domain.ErrPortNotFound, fmt.Sprintf("serial port %s was not found (WinError %d)", p, errno), true
	default:
		return "", "", false
	}
}

func portAccessDeniedHint(port string) string {
	p := displayPort(port)
	return fmt.Sprintf(
		"Close any other serial monitor or IDE holding %s (e.g., Arduino IDE Serial Monitor, PuTTY, PlatformIO, CoolTerm). "+
			"For read-only inspection on Windows, check which process owns the handle using Resource Monitor (CPU -> Associated Handles) or Sysinternals Process Explorer/Handle. "+
			"If no process holds %s, unplug and replug the USB cable or re-check Device Manager driver status. "+
			"Note: arduino-doctor-mcp will not automatically terminate external OS processes.",
		p, p,
	)
}
