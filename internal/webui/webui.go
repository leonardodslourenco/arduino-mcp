package webui

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

const (
	// MaxHTMLBytes caps both embedded and override Workbench HTML payloads at 10 MiB.
	MaxHTMLBytes = 10 << 20

	// SourceEmbedded indicates HTML is served from the compiled-in //go:embed asset.
	SourceEmbedded = "embedded"
	// SourceOverride indicates HTML is read from a validated local ARDUINO_MCP_APP_HTML file.
	SourceOverride = "override"
)

//go:embed dist/workbench.html
var embeddedWorkbenchHTML []byte

// Provider supplies validated single-file HTML for the SEP-1865 Workbench MCP App resource.
type Provider interface {
	ReadWorkbenchHTML(ctx context.Context) (string, error)
	Size() int
	Source() string
}

type embeddedProvider struct{}

// EmbeddedProvider returns the default provider backed by the committed //go:embed bundle.
func EmbeddedProvider() Provider {
	return embeddedProvider{}
}

func (embeddedProvider) Source() string { return SourceEmbedded }

func (embeddedProvider) Size() int { return len(embeddedWorkbenchHTML) }

func (embeddedProvider) ReadWorkbenchHTML(ctx context.Context) (string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", domain.WrapError(domain.ErrInternal, "workbench HTML read canceled", "", err)
		}
	}
	if err := validateHTMLPayload(embeddedWorkbenchHTML, "embedded workbench.html"); err != nil {
		return "", err
	}
	return string(embeddedWorkbenchHTML), nil
}

type overrideProvider struct {
	cleanedPath string
	size        atomic.Int64
}

// NewProvider returns EmbeddedProvider when overridePath is empty or whitespace.
// When set, overridePath is strictly validated as a local regular UTF-8 .html/.htm
// file <= 10 MiB (rejecting URLs, UNC/device paths, Windows ADS, and symlinks)
// both at startup and on every ReadWorkbenchHTML call.
func NewProvider(overridePath string) (Provider, error) {
	trimmed := strings.TrimSpace(overridePath)
	if trimmed == "" {
		return EmbeddedProvider(), nil
	}
	if err := validateOverridePathSyntax(trimmed, runtime.GOOS == "windows"); err != nil {
		return nil, err
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to resolve ARDUINO_MCP_APP_HTML path %q", trimmed),
			"Provide a valid local path to a .html or .htm file.",
			err,
		)
	}
	cleaned := filepath.Clean(absPath)
	if err := validateOverridePathSyntax(cleaned, runtime.GOOS == "windows"); err != nil {
		return nil, err
	}

	p := &overrideProvider{cleanedPath: cleaned}
	data, err := readValidatedOverride(cleaned)
	if err != nil {
		return nil, err
	}
	p.size.Store(int64(len(data)))
	return p, nil
}

func (p *overrideProvider) Source() string { return SourceOverride }

func (p *overrideProvider) Size() int { return int(p.size.Load()) }

func (p *overrideProvider) ReadWorkbenchHTML(ctx context.Context) (string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", domain.WrapError(domain.ErrInternal, "workbench HTML read canceled", "", err)
		}
	}
	if err := validateOverridePathSyntax(p.cleanedPath, runtime.GOOS == "windows"); err != nil {
		return "", err
	}
	data, err := readValidatedOverride(p.cleanedPath)
	if err != nil {
		return "", err
	}
	p.size.Store(int64(len(data)))
	return string(data), nil
}

func validateOverridePathSyntax(raw string, isWindows bool) error {
	if raw == "" {
		return domain.NewError(
			domain.ErrValidation,
			"ARDUINO_MCP_APP_HTML path must not be empty",
			"Provide a local path to a regular .html or .htm file, or unset ARDUINO_MCP_APP_HTML.",
		)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return domain.NewError(
				domain.ErrValidation,
				"ARDUINO_MCP_APP_HTML contains invalid control characters",
				"Remove NUL or control characters from ARDUINO_MCP_APP_HTML.",
			)
		}
	}
	if strings.Contains(raw, "://") {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML must be a local file path, not a URL: %q", raw),
			"Point ARDUINO_MCP_APP_HTML to a local regular .html or .htm file.",
		)
	}
	if strings.HasPrefix(raw, `\\`) || strings.HasPrefix(raw, "//") {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("UNC and Windows device paths are not permitted in ARDUINO_MCP_APP_HTML: %q", raw),
			"Use a local filesystem path.",
		)
	}
	if len(raw) >= 3 && (raw[0] == '\\' || raw[0] == '/') && raw[1] == '?' && raw[2] == '?' && (len(raw) == 3 || raw[3] == '\\' || raw[3] == '/') {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("NT device paths are not permitted in ARDUINO_MCP_APP_HTML: %q", raw),
			"Use a local filesystem path.",
		)
	}
	if isWindows {
		rest := raw
		if len(raw) >= 2 && isASCIILetter(raw[0]) && raw[1] == ':' {
			rest = raw[2:]
		}
		if strings.ContainsRune(rest, ':') {
			return domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("ARDUINO_MCP_APP_HTML must not contain ':' beyond a Windows drive prefix: %q", raw),
				"Alternate data streams and embedded colons are not permitted.",
			)
		}
	}
	ext := strings.ToLower(filepath.Ext(raw))
	if ext != ".html" && ext != ".htm" {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML must have a .html or .htm extension (got %q)", ext),
			"Point ARDUINO_MCP_APP_HTML to a single-file .html or .htm bundle.",
		)
	}
	return nil
}

func readValidatedOverride(cleanedPath string) ([]byte, error) {
	outerLinfo, err := os.Lstat(cleanedPath)
	if err != nil {
		return nil, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to inspect ARDUINO_MCP_APP_HTML file %q", cleanedPath),
			"Ensure the file exists, is readable, and is a regular .html/.htm file.",
			err,
		)
	}
	if outerLinfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML %q must not be a symlink or reparse point", cleanedPath),
			"Use a regular local .html or .htm file.",
		)
	}
	if !outerLinfo.Mode().IsRegular() {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML %q is not a regular file", cleanedPath),
			"Use a regular local .html or .htm file.",
		)
	}

	dir := filepath.Dir(cleanedPath)
	base := filepath.Base(cleanedPath)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to open parent directory for ARDUINO_MCP_APP_HTML %q", cleanedPath),
			"Verify directory permissions.",
			err,
		)
	}
	defer root.Close()

	linfo, err := root.Lstat(base)
	if err != nil {
		return nil, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to inspect ARDUINO_MCP_APP_HTML entry %q", cleanedPath),
			"Ensure the file exists and is readable.",
			err,
		)
	}
	if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML %q must not be a symlink or reparse point", cleanedPath),
			"Use a regular local .html or .htm file.",
		)
	}
	if !linfo.Mode().IsRegular() {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML %q is not a regular file", cleanedPath),
			"Use a regular local .html or .htm file.",
		)
	}
	if !os.SameFile(outerLinfo, linfo) {
		return nil, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML %q changed during validation", cleanedPath),
			"Ensure no concurrent process replaces the override HTML file.",
		)
	}

	f, err := fsguard.OpenRootRegularNoFollow(root, base)
	if err != nil {
		return nil, domain.WrapError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML %q failed safe root-confined open", cleanedPath),
			"Ensure the target is a regular file and not a symlink or reparse point.",
			err,
		)
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, domain.WrapError(domain.ErrValidation, "failed to stat ARDUINO_MCP_APP_HTML file", "", err)
	}
	if !finfo.Mode().IsRegular() {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML %q is not a regular file", cleanedPath),
			"Use a regular local .html or .htm file.",
		)
	}
	if !os.SameFile(linfo, finfo) || !os.SameFile(outerLinfo, finfo) {
		return nil, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML %q changed while opening", cleanedPath),
			"Ensure no concurrent process replaces the override HTML file.",
		)
	}
	if finfo.Size() > MaxHTMLBytes {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ARDUINO_MCP_APP_HTML %q exceeds maximum size of %d bytes", cleanedPath, MaxHTMLBytes),
			"Provide a compact HTML bundle <= 10 MiB.",
		)
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxHTMLBytes+1))
	if err != nil {
		return nil, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to read ARDUINO_MCP_APP_HTML %q", cleanedPath),
			"Verify file permissions.",
			err,
		)
	}
	if err := validateHTMLPayload(data, cleanedPath); err != nil {
		return nil, err
	}
	return data, nil
}

func validateHTMLPayload(data []byte, label string) error {
	if len(data) == 0 {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("workbench HTML %q must not be empty", label),
			"Provide a non-empty UTF-8 HTML document.",
		)
	}
	if len(data) > MaxHTMLBytes {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("workbench HTML %q exceeds maximum size of %d bytes", label, MaxHTMLBytes),
			"Provide a compact HTML bundle <= 10 MiB.",
		)
	}
	if !utf8.Valid(data) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("workbench HTML %q is not valid UTF-8", label),
			"Encode the HTML document as valid UTF-8.",
		)
	}
	return nil
}

func isASCIILetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}
