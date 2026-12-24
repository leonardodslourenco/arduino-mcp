package serialmon

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"go.bug.st/serial"
)

var (
	portLockTextPatterns = []string{
		"access is denied",
		"winerror 5",
		"winerror 32",
		"winerror 170",
		"permissionerror",
		"permission denied",
		"resource busy",
		"device or resource busy",
		"port is busy",
		"port busy",
		"sharing violation",
		"being used by another process",
	}

	portLockTokenRegex = regexp.MustCompile(`\b(eacces|eperm|ebusy)\b`)

	portNotFoundPatterns = []string{
		"filenotfounderror",
		"cannot find the file specified",
		"the system cannot find the file specified",
		"no such file or directory",
		"port not found",
		"does not exist",
	}
)

// ClassifyPortError maps serial transport, OS errno, and CLI/text errors into
// structured *domain.DoctorError values with non-destructive remediation hints.
func ClassifyPortError(port string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := domain.AsDoctorError(err); ok {
		return err
	}

	if code, msg, ok := classifySerialPortError(port, err); ok {
		return buildPortDoctorError(code, port, msg, err)
	}
	if code, msg, ok := classifyOSError(port, err); ok {
		return buildPortDoctorError(code, port, msg, err)
	}

	text := err.Error()
	if matchLockText(text) {
		return buildPortDoctorError(
			domain.ErrPortAccessDenied,
			port,
			fmt.Sprintf("access denied or port busy for %s", displayPort(port)),
			err,
		)
	}
	if matchNotFoundText(text) {
		return domain.WrapError(
			domain.ErrPortNotFound,
			fmt.Sprintf("serial port %s was not found", displayPort(port)),
			portNotFoundHint(),
			err,
		).WithDetails(map[string]any{"port": port})
	}
	return err
}

// ClassifyPortLockText inspects CLI or stderr text (e.g., from esptool or arduino-cli)
// and returns a structured ErrPortAccessDenied error only when an explicit busy, lock,
// or permission-denied token is present. Bare "could not open port" strings return nil.
func ClassifyPortLockText(port, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if !matchLockText(text) {
		return nil
	}
	return buildPortDoctorError(
		domain.ErrPortAccessDenied,
		port,
		fmt.Sprintf("access denied or port busy for %s", displayPort(port)),
		nil,
	).WithDetails(map[string]any{
		"port":     port,
		"raw_text": truncateForDetail(text, 512),
	})
}

func classifySerialPortError(port string, err error) (domain.ErrorCode, string, bool) {
	var code serial.PortErrorCode
	var matched bool

	var pePtr *serial.PortError
	if errors.As(err, &pePtr) && pePtr != nil {
		code = pePtr.Code()
		matched = true
	} else {
		var peVal serial.PortError
		if errors.As(err, &peVal) {
			code = peVal.Code()
			matched = true
		}
	}
	if !matched {
		return "", "", false
	}

	p := displayPort(port)
	switch code {
	case serial.PortBusy:
		return domain.ErrPortAccessDenied, fmt.Sprintf("serial port %s is busy or held by another process", p), true
	case serial.PermissionDenied:
		return domain.ErrPortAccessDenied, fmt.Sprintf("permission denied opening serial port %s", p), true
	case serial.PortNotFound:
		return domain.ErrPortNotFound, fmt.Sprintf("serial port %s was not found", p), true
	case serial.InvalidSerialPort, serial.InvalidSpeed, serial.InvalidDataBits,
		serial.InvalidParity, serial.InvalidStopBits, serial.InvalidTimeoutValue:
		return domain.ErrValidation, fmt.Sprintf("invalid serial configuration for %s: %v", p, err), true
	default:
		return "", "", false
	}
}

func buildPortDoctorError(code domain.ErrorCode, port, msg string, cause error) *domain.DoctorError {
	var hint string
	switch code {
	case domain.ErrPortAccessDenied:
		hint = portAccessDeniedHint(port)
	case domain.ErrPortNotFound:
		hint = portNotFoundHint()
	default:
		hint = "Verify serial port name and configuration parameters."
	}
	docErr := domain.WrapError(code, msg, hint, cause)
	if port != "" {
		docErr.WithDetails(map[string]any{"port": port})
	}
	return docErr
}

func matchLockText(text string) bool {
	lower := strings.ToLower(text)
	for _, pat := range portLockTextPatterns {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return portLockTokenRegex.MatchString(lower)
}

func matchNotFoundText(text string) bool {
	lower := strings.ToLower(text)
	for _, pat := range portNotFoundPatterns {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

func portNotFoundHint() string {
	return "Verify the board is connected via a USB data cable, check the OS port list (board_list), and confirm the port did not re-enumerate after reset."
}

func displayPort(port string) string {
	if strings.TrimSpace(port) == "" {
		return "<unknown>"
	}
	return port
}

func truncateForDetail(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}
