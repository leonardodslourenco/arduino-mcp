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
	maxFQBNLength        = 1024
	maxPortLength        = 256
	maxCoreSpecLength    = 128
	maxLibrarySpecLength = 128
	minSearchQueryLength = 2
	maxSearchQueryLength = 128
)

var (
	fqbnBaseRegex     = regexp.MustCompile(`^[a-zA-Z0-9_-]+:[a-zA-Z0-9_-]+:[a-zA-Z0-9_-]+$`)
	fqbnOptKeyRegex   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	fqbnOptValRegex   = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	coreSegmentRegex  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	pkgVersionRegex   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]*$`)
	winPortRegex      = regexp.MustCompile(`^(?i)(\\\\\.\\)?COM([1-9][0-9]{0,2})$`)
	unixPortRe        = regexp.MustCompile(`^/dev/(tty(USB|ACM|AMA|S)[0-9]+|tty\.[A-Za-z0-9._-]+|cu\.[A-Za-z0-9._-]+|serial/by-(id|path)/[A-Za-z0-9_][A-Za-z0-9._:+-]*)$`)
	hexAddrRegex      = regexp.MustCompile(`^0x[0-9a-fA-F]{8}$`)
	disallowedArchive = []string{".tar.bz2", ".tar.xz", ".tar.gz", ".zip", ".git", ".tar", ".tgz"}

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

// ValidateCoreSpec validates an Arduino core identifier formatted as packager:arch[@version].
func ValidateCoreSpec(spec string) error {
	if spec == "" || len(spec) > maxCoreSpecLength {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid core spec %q", spec),
			"Provide a core spec formatted as packager:arch or packager:arch@version (1..128 chars).",
		)
	}
	if strings.HasPrefix(spec, "-") ||
		hasControlOrWhitespace(spec) ||
		strings.Contains(spec, "..") ||
		strings.Contains(spec, "://") ||
		strings.ContainsAny(spec, `/\`) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid core spec %q", spec),
			"Core spec must match packager:arch[@version] with no URLs, paths, '..', whitespace, or leading '-'.",
		)
	}
	if strings.Count(spec, "@") > 1 {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid core spec %q: multiple '@' separators", spec),
			"Core spec may include at most one @version suffix.",
		)
	}
	base, version, hasVersion := strings.Cut(spec, "@")
	if hasVersion && (version == "" || !pkgVersionRegex.MatchString(version)) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid core version %q in %q", version, spec),
			"Core version must start with an alphanumeric character and match [a-zA-Z0-9._+-]+ without '..'.",
		)
	}
	if strings.Count(base, ":") != 1 {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid core spec %q: expected packager:arch format", spec),
			"Provide a core spec such as esp32:esp32 or arduino:avr@1.8.6.",
		)
	}
	packager, arch, _ := strings.Cut(base, ":")
	if !coreSegmentRegex.MatchString(packager) || !coreSegmentRegex.MatchString(arch) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid core spec %q", spec),
			"Packager and architecture segments must match [a-zA-Z0-9][a-zA-Z0-9._-]* without '..'.",
		)
	}
	return nil
}

// ValidateLibrarySpec validates an Arduino library index identifier formatted as Name[@version].
// It rejects URLs, git specs, local paths, archive suffixes, shell metacharacters, and flag injection.
func ValidateLibrarySpec(spec string) error {
	if spec == "" || len(spec) > maxLibrarySpecLength {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid library spec %q", spec),
			"Provide a library index name such as ArduinoJson or 'Adafruit GFX Library@1.11.11' (1..128 chars).",
		)
	}
	if strings.TrimSpace(spec) != spec || strings.HasPrefix(spec, "-") || hasControlChar(spec) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid library spec %q", spec),
			"Library spec must not have leading/trailing whitespace, control characters, or a leading '-'.",
		)
	}
	lowerSpec := strings.ToLower(spec)
	if strings.Contains(lowerSpec, "://") ||
		strings.Contains(lowerSpec, "git@") ||
		strings.Contains(spec, "..") ||
		strings.ContainsAny(spec, `/\`) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("disallowed library source in %q", spec),
			"Only Arduino Library Index names (optionally pinned with @version) are allowed; URLs, git specs, and paths are rejected.",
		)
	}
	if strings.Count(spec, "@") > 1 {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid library spec %q: multiple '@' separators", spec),
			"Library spec may include at most one @version suffix.",
		)
	}
	name, version, hasVersion := strings.Cut(spec, "@")
	if name == "" || strings.TrimSpace(name) != name || strings.HasPrefix(name, "-") || strings.Contains(name, "  ") {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid library name %q in %q", name, spec),
			"Library name must be non-empty, trimmed, allow only single internal spaces, and not start with '-'.",
		)
	}
	if strings.ContainsAny(name, `;|&$`+"`"+`<>(){}"'/\`) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid characters in library name %q", name),
			"Library name must not contain shell or path metacharacters.",
		)
	}
	lowerName := strings.ToLower(name)
	for _, suffix := range disallowedArchive {
		if strings.HasSuffix(lowerSpec, suffix) || strings.HasSuffix(lowerName, suffix) {
			return domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("disallowed archive or repository suffix in library spec %q", spec),
				"Only Arduino Library Index names are allowed; .zip, .git, and tarball sources are rejected.",
			)
		}
	}
	if hasVersion && (version == "" || !pkgVersionRegex.MatchString(version)) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid library version %q in %q", version, spec),
			"Library version must start with an alphanumeric character and match [a-zA-Z0-9._+-]+ without '..'.",
		)
	}
	return nil
}

// ParseSearchQuery validates and tokenizes an Arduino library search query into safe CLI arguments.
func ParseSearchQuery(query string) ([]string, error) {
	if hasControlChar(query) {
		return nil, domain.NewError(
			domain.ErrValidation,
			"search query must not contain control characters",
			"Provide a plain-text search query between 2 and 128 characters.",
		)
	}
	trimmed := strings.TrimSpace(query)
	if len(trimmed) < minSearchQueryLength || len(trimmed) > maxSearchQueryLength {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("search query length must be between %d and %d characters", minSearchQueryLength, maxSearchQueryLength),
			"Provide a search term such as 'WiFi' or 'Adafruit GFX'.",
		)
	}
	tokens := strings.Fields(trimmed)
	if len(tokens) == 0 {
		return nil, domain.NewError(
			domain.ErrValidation,
			"search query must contain at least one search term",
			"Provide a search term such as 'WiFi' or 'Adafruit GFX'.",
		)
	}
	for _, tok := range tokens {
		if strings.HasPrefix(tok, "-") {
			return nil, domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("search query token %q must not start with '-'", tok),
				"Remove leading hyphens from search terms.",
			)
		}
	}
	return tokens, nil
}

// ValidateSearchQuery validates an Arduino library search query.
func ValidateSearchQuery(query string) error {
	_, err := ParseSearchQuery(query)
	return err
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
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
