//go:build !windows

package serialmon

import (
	"errors"
	"fmt"
	"syscall"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

func classifyOSError(port string, err error) (domain.ErrorCode, string, bool) {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return "", "", false
	}
	p := displayPort(port)
	switch errno {
	case syscall.EACCES, syscall.EPERM:
		return domain.ErrPortAccessDenied, fmt.Sprintf("permission denied opening %s (%s)", p, errno.Error()), true
	case syscall.EBUSY:
		return domain.ErrPortAccessDenied, fmt.Sprintf("serial port %s is busy (%s)", p, errno.Error()), true
	case syscall.ENOENT:
		return domain.ErrPortNotFound, fmt.Sprintf("serial port %s was not found (%s)", p, errno.Error()), true
	default:
		return "", "", false
	}
}

func portAccessDeniedHint(port string) string {
	p := displayPort(port)
	return fmt.Sprintf(
		"Close any other serial monitor or IDE holding %s (e.g., Arduino IDE Serial Monitor, screen, minicom, PlatformIO). "+
			"For read-only inspection on Unix/macOS, run `lsof %s` or `fuser %s` to identify the owning process. "+
			"On Linux, ensure your user belongs to the `dialout` (Debian/Ubuntu) or `uucp` (Arch/Fedora) group and re-login if recently added. "+
			"If the port remains unresponsive, unplug and replug the USB cable. "+
			"Note: arduino-doctor-mcp will not automatically terminate external OS processes.",
		p, p, p,
	)
}
