package fsguard

import (
	"fmt"
	"net/url"
	"path"
	"runtime"
	"strings"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

// ParseFileURI strictly parses a local file:// URI into a clean local filesystem path.
// Remote hosts, UNC/device paths, queries, fragments, userinfo, control characters,
// drive-relative paths, and bare filesystem roots are rejected with ErrValidation.
func ParseFileURI(rawURI string) (string, error) {
	return parseFileURI(rawURI, runtime.GOOS == "windows")
}

func parseFileURI(rawURI string, isWindows bool) (string, error) {
	if rawURI == "" {
		return "", domain.NewError(
			domain.ErrValidation,
			"file URI must not be empty",
			"Provide a valid local file:// URI.",
		)
	}
	if hasInvalidPathChars(rawURI) {
		return "", domain.NewError(
			domain.ErrValidation,
			"file URI contains invalid control characters",
			"Remove NUL or control characters from the file URI.",
		)
	}
	if len(rawURI) < 7 || !strings.EqualFold(rawURI[:7], "file://") {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("unsupported or malformed file URI %q", rawURI),
			"Use a standard local URI starting with file:///.",
		)
	}
	// Reject raw '#' anywhere so trailing empty fragments like "file:///tmp#" are caught.
	if strings.ContainsRune(rawURI, '#') {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("file URI %q must not contain a fragment", rawURI),
			"Remove the '#' fragment from the file URI.",
		)
	}

	u, err := url.Parse(rawURI)
	if err != nil {
		return "", domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to parse file URI %q", rawURI),
			"Provide a valid RFC 8089 local file:// URI.",
			err,
		)
	}
	if !strings.EqualFold(u.Scheme, "file") {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("unsupported URI scheme %q (expected file)", u.Scheme),
			"Use a local file:// URI.",
		)
	}
	if u.User != nil {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("file URI %q must not contain userinfo", rawURI),
			"Remove user credentials from the file URI.",
		)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("file URI %q must not contain a query string", rawURI),
			"Remove the query string from the file URI.",
		)
	}
	if u.Fragment != "" {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("file URI %q must not contain a fragment", rawURI),
			"Remove the fragment from the file URI.",
		)
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("remote or UNC host %q is not allowed in file URI", u.Host),
			"Use a local file:/// URI (or file://localhost/...).",
		)
	}

	// Single-decoded path from url.URL.Path (never double-decode).
	p := u.Path
	if p == "" {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("file URI %q has an empty path", rawURI),
			"Provide a local directory path in the file URI.",
		)
	}
	if hasInvalidPathChars(p) {
		return "", domain.NewError(
			domain.ErrValidation,
			"decoded file URI path contains invalid control characters",
			"Remove percent-encoded NUL or control characters from the file URI.",
		)
	}
	if strings.HasPrefix(p, "//") || strings.HasPrefix(p, `\\`) || isUNCOrDevicePath(p) {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("UNC and device paths are not allowed in file URI %q", rawURI),
			"Use a local filesystem directory path.",
		)
	}

	if isWindows {
		if len(p) >= 3 && p[0] == '/' && isASCIILetter(p[1]) && p[2] == ':' {
			if len(p) > 3 && p[3] != '/' {
				return "", domain.NewError(
					domain.ErrValidation,
					fmt.Sprintf("drive-relative path in file URI %q is not permitted", rawURI),
					"Use a full Windows drive URI such as file:///C:/path/to/workspace.",
				)
			}
			p = p[1:]
		} else if len(p) >= 2 && isASCIILetter(p[0]) && p[1] == ':' {
			if len(p) > 2 && p[2] != '/' {
				return "", domain.NewError(
					domain.ErrValidation,
					fmt.Sprintf("drive-relative path in file URI %q is not permitted", rawURI),
					"Use a full Windows drive URI such as file:///C:/path/to/workspace.",
				)
			}
		}
		p = strings.ReplaceAll(p, "/", `\`)
	}

	if isUNCOrDevicePath(p) || isDisallowedVolume(p) {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("UNC, device, or disallowed volume paths are not allowed in file URI %q", rawURI),
			"Use a local filesystem directory path.",
		)
	}

	cleaned := cleanURIPath(p, isWindows)
	if cleaned == "" || cleaned == "." {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("file URI %q does not resolve to an absolute local path", rawURI),
			"Provide a valid absolute local directory path.",
		)
	}
	if isBareFilesystemRootPath(cleaned, isWindows) {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("bare filesystem root %q is not permitted as an MCP root", cleaned),
			"Provide a specific workspace directory rather than a filesystem or drive root.",
		)
	}
	return cleaned, nil
}

// FormatFileURI strictly formats a local absolute filesystem path into a canonical
// RFC 8089 file:// URI (the round-trip inverse of ParseFileURI).
// Relative paths, control characters, UNC/device paths, Windows ADS colons, and
// bare OS roots are rejected with ErrValidation.
func FormatFileURI(absPath string) (string, error) {
	return formatFileURI(absPath, runtime.GOOS == "windows")
}

func formatFileURI(absPath string, isWindows bool) (string, error) {
	if absPath == "" {
		return "", domain.NewError(
			domain.ErrValidation,
			"path must not be empty when formatting file URI",
			"Provide a local absolute filesystem path.",
		)
	}
	if hasInvalidPathChars(absPath) {
		return "", domain.NewError(
			domain.ErrValidation,
			"path contains invalid control characters",
			"Remove NUL or control characters from the path.",
		)
	}
	if strings.HasPrefix(absPath, "//") || strings.HasPrefix(absPath, `\\`) || isUNCOrDevicePath(absPath) {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("UNC and device paths are not allowed in file URI: %q", absPath),
			"Use a local filesystem path.",
		)
	}

	if isWindows {
		if len(absPath) < 2 || !isASCIILetter(absPath[0]) || absPath[1] != ':' {
			return "", domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("path %q must be an absolute Windows drive path", absPath),
				"Use a full path such as C:\\path\\to\\file.",
			)
		}
		if len(absPath) == 2 {
			return "", domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("bare filesystem root %q is not permitted as a file URI", absPath),
				"Provide a specific path beneath the drive root.",
			)
		}
		if absPath[2] != '\\' && absPath[2] != '/' {
			return "", domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("drive-relative path %q is not permitted", absPath),
				"Use a full path such as C:\\path\\to\\file.",
			)
		}
		if strings.ContainsRune(absPath[2:], ':') {
			return "", domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("path %q contains an invalid ':' character", absPath),
				"Alternate data streams and embedded colons are not permitted.",
			)
		}
	} else {
		if !strings.HasPrefix(absPath, "/") {
			return "", domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("path %q must be absolute", absPath),
				"Provide an absolute filesystem path starting with '/'.",
			)
		}
	}

	cleaned := cleanURIPath(absPath, isWindows)
	if cleaned == "" || cleaned == "." {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("path %q does not resolve to an absolute local path", absPath),
			"Provide a valid absolute local filesystem path.",
		)
	}
	if isBareFilesystemRootPath(cleaned, isWindows) {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("bare filesystem root %q is not permitted as a file URI", cleaned),
			"Provide a specific file or directory path rather than a filesystem or drive root.",
		)
	}

	var b strings.Builder
	b.WriteString("file:///")
	if isWindows {
		b.WriteString(cleaned[:2])
		rest := cleaned[2:]
		for _, seg := range strings.Split(rest, `\`) {
			if seg == "" {
				continue
			}
			b.WriteByte('/')
			b.WriteString(url.PathEscape(seg))
		}
		return b.String(), nil
	}

	first := true
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" {
			continue
		}
		if !first {
			b.WriteByte('/')
		}
		first = false
		b.WriteString(url.PathEscape(seg))
	}
	return b.String(), nil
}

func cleanURIPath(p string, isWindows bool) string {
	if p == "" {
		return ""
	}
	if !isWindows {
		return path.Clean(p)
	}
	norm := strings.ReplaceAll(p, `\`, "/")
	if len(norm) >= 2 && isASCIILetter(norm[0]) && norm[1] == ':' {
		vol := norm[:2]
		rest := norm[2:]
		if rest == "" || rest == "/" {
			return vol + `\`
		}
		cleanedRest := path.Clean("/" + strings.TrimLeft(rest, "/"))
		return vol + strings.ReplaceAll(cleanedRest, "/", `\`)
	}
	return strings.ReplaceAll(path.Clean(norm), "/", `\`)
}

func isBareFilesystemRoot(canonicalPath string) bool {
	return isBareFilesystemRootPath(canonicalPath, runtime.GOOS == "windows")
}

func isBareFilesystemRootPath(p string, isWindows bool) bool {
	if p == "" {
		return false
	}
	if !isWindows {
		return path.Clean(p) == "/"
	}
	norm := strings.ReplaceAll(p, "/", `\`)
	if norm == `\` {
		return true
	}
	if len(norm) >= 2 && isASCIILetter(norm[0]) && norm[1] == ':' {
		rest := norm[2:]
		if rest == "" || rest == `\` {
			return true
		}
		return path.Clean(strings.ReplaceAll(rest, `\`, "/")) == "/"
	}
	return false
}

func isASCIILetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}
