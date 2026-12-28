package fsguard

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

const (
	maxFQBNLength = 1024
	maxPortLength = 256
)

var (
	fqbnBaseRegex   = regexp.MustCompile(`^[a-zA-Z0-9_-]+:[a-zA-Z0-9_-]+:[a-zA-Z0-9_-]+$`)
	fqbnOptKeyRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	fqbnOptValRegex = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	winPortRegex    = regexp.MustCompile(`^(?i)(\\\\\.\\)?COM([1-9][0-9]{0,2})$`)
	unixPortRe      = regexp.MustCompile(`^/dev/(tty(USB|ACM|AMA|S)[0-9]+|tty\.[A-Za-z0-9._-]+|cu\.[A-Za-z0-9._-]+|serial/by-(id|path)/[A-Za-z0-9_][A-Za-z0-9._:+-]*)$`)
	hexAddrRegex    = regexp.MustCompile(`^0x[0-9a-fA-F]{8}$`)

	// evalSymlinks is an injectable hook for unit testing Linux /dev/serial/by-{id,path}/* canonicalization.
	evalSymlinks = filepath.EvalSymlinks
)

// ValidateFQBN validates an Arduino Fully Qualified Board Name against the
// strict vendor:arch:board[:key=val,...] allowlist.
func ValidateFQBN(fqbn string) error {
	if fqbn == "" {
		return domain.NewError(
			domain.ErrValidation,
			"FQBN must not be empty",
			"Provide a valid FQBN such as esp32:esp32:esp32 or arduino:avr:uno.",
		)
	}
	if len(fqbn) > maxFQBNLength {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("FQBN exceeds maximum length of %d characters", maxFQBNLength),
			"Verify the board FQBN and option list.",
		)
	}
	if strings.HasPrefix(fqbn, "-") {
		return domain.NewError(
			domain.ErrValidation,
			"FQBN must not start with '-'",
			"Provide a valid FQBN in vendor:arch:board[:options] format.",
		)
	}
	if hasControlOrWhitespace(fqbn) || strings.Contains(fqbn, "..") {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid FQBN %q", fqbn),
			"FQBN must match vendor:arch:board[:key=val,...] with no whitespace, '..', or shell characters.",
		)
	}
	parts := strings.SplitN(fqbn, ":", 4)
	if len(parts) < 3 {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid FQBN %q", fqbn),
			"FQBN must match vendor:arch:board[:key=val,...] with no whitespace or shell characters.",
		)
	}
	base := parts[0] + ":" + parts[1] + ":" + parts[2]
	if !fqbnBaseRegex.MatchString(base) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid FQBN %q", fqbn),
			"FQBN must match vendor:arch:board[:key=val,...] with no whitespace or shell characters.",
		)
	}
	if len(parts) == 4 {
		if parts[3] == "" {
			return domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("invalid FQBN %q: empty options segment", fqbn),
				"Remove the trailing ':' or provide valid key=val options.",
			)
		}
		for _, pair := range strings.Split(parts[3], ",") {
			if strings.Count(pair, "=") != 1 {
				return domain.NewError(
					domain.ErrValidation,
					fmt.Sprintf("invalid FQBN option %q in %q", pair, fqbn),
					"FQBN options must be comma-separated key=val pairs.",
				)
			}
			key, val, _ := strings.Cut(pair, "=")
			if !fqbnOptKeyRegex.MatchString(key) || !fqbnOptValRegex.MatchString(val) || strings.Contains(val, "..") || val == "." {
				return domain.NewError(
					domain.ErrValidation,
					fmt.Sprintf("invalid FQBN option %q in %q", pair, fqbn),
					"FQBN option keys must be alphanumeric (allowing internal '_'/'-') and values must match [a-zA-Z0-9._-]+ without '..' or bare '.'.",
				)
			}
		}
	}
	return nil
}

// ValidatePort validates a serial port identifier for the current operating system.
func ValidatePort(port string) error {
	return ValidatePortForOS(port, runtime.GOOS)
}

// ValidatePortForOS validates a serial port identifier for the specified GOOS.
func ValidatePortForOS(port, goos string) error {
	if port == "" || len(port) > maxPortLength || hasControlOrWhitespace(port) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid serial port %q", port),
			"Provide a valid serial port name (e.g., COM5 on Windows or /dev/ttyUSB0 on Linux/macOS).",
		)
	}
	if goos == "windows" {
		if !winPortRegex.MatchString(port) {
			return domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("invalid Windows serial port %q", port),
				`Windows serial ports must match COM1..COM999 or \\.\COM1..\\.\COM999.`,
			)
		}
		return nil
	}
	if strings.Contains(port, "..") || !unixPortRe.MatchString(port) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid Unix serial port %q", port),
			"Unix serial ports must match /dev/ttyUSB*, /dev/ttyACM*, /dev/ttyAMA*, /dev/ttyS*, /dev/tty.*, /dev/cu.*, /dev/serial/by-id/*, or /dev/serial/by-path/*.",
		)
	}
	return nil
}

// NormalizePortKey validates and canonicalizes a serial port key for the current OS.
func NormalizePortKey(port string) (string, error) {
	return NormalizePortKeyForOS(port, runtime.GOOS)
}

// NormalizePortKeyForOS validates and canonicalizes a serial port key for the specified GOOS.
func NormalizePortKeyForOS(port, goos string) (string, error) {
	if err := ValidatePortForOS(port, goos); err != nil {
		return "", err
	}
	if goos == "windows" {
		trimmed := strings.TrimPrefix(port, `\\.\`)
		return strings.ToUpper(trimmed), nil
	}
	if goos == "linux" && (strings.HasPrefix(port, "/dev/serial/by-id/") || strings.HasPrefix(port, "/dev/serial/by-path/")) {
		target, err := evalSymlinks(port)
		if err != nil {
			if os.IsNotExist(err) {
				return path.Clean(port), nil
			}
			return "", domain.WrapError(
				domain.ErrValidation,
				fmt.Sprintf("failed to resolve serial port symlink %q", port),
				"Verify the serial device symlink exists and points to a valid serial device.",
				err,
			)
		}
		if err := ValidatePortForOS(target, goos); err != nil {
			return "", domain.WrapError(
				domain.ErrValidation,
				fmt.Sprintf("serial port symlink %q resolves to invalid target %q", port, target),
				"Serial device symlinks must resolve to a valid /dev/tty* serial device.",
				err,
			)
		}
		return path.Clean(target), nil
	}
	return path.Clean(port), nil
}

// ValidateHexAddr validates an 8-digit lowercase-prefixed hexadecimal address (0xXXXXXXXX).
func ValidateHexAddr(addr string) error {
	if !hexAddrRegex.MatchString(addr) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid hexadecimal address %q", addr),
			"Addresses must be 8-digit hex values formatted as 0xXXXXXXXX.",
		)
	}
	return nil
}

func hasControlOrWhitespace(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}
