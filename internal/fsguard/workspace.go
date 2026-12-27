package fsguard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

// ResolveOpts configures existence and type checks performed by PathGuard.Resolve.
type ResolveOpts struct {
	MustExist  bool
	MustBeDir  bool
	MustBeFile bool
	AllowRoot  bool
}

// WorkspaceSource describes where active workspace roots originated.
type WorkspaceSource string

const (
	WorkspaceSourceFlag     WorkspaceSource = "flag"
	WorkspaceSourceEnv      WorkspaceSource = "env"
	WorkspaceSourceMCPRoots WorkspaceSource = "mcp_roots"
	WorkspaceSourceCWD      WorkspaceSource = "cwd"
)

// PathGuard enforces canonical filesystem containment under a fixed root directory.
type PathGuard interface {
	Root() string
	Resolve(rawPath string, opts ResolveOpts) (string, error)
	Rel(absPath string) (string, error)
}

// WorkspaceResolver extends PathGuard with multi-root ownership and provenance metadata.
type WorkspaceResolver interface {
	PathGuard
	Roots() []string
	Source() WorkspaceSource
	IsPinned() bool
	OwningGuard(absPath string) (*WorkspaceGuard, error)
}

var _ WorkspaceResolver = (*WorkspaceGuard)(nil)

type rootGuard struct {
	canonicalRoot string
}

// WorkspaceGuard confines read/write workspace operations (sketches, build directories,
// manifests, and ELF artifacts) to a canonical workspace root.
type WorkspaceGuard struct {
	rootGuard
}

// Roots returns a fresh slice containing this guard's canonical workspace root.
func (g *WorkspaceGuard) Roots() []string {
	return []string{g.canonicalRoot}
}

// Source returns the empty string for standalone WorkspaceGuard instances.
func (g *WorkspaceGuard) Source() WorkspaceSource {
	return ""
}

// IsPinned always returns true for standalone WorkspaceGuard instances.
func (g *WorkspaceGuard) IsPinned() bool {
	return true
}

// OwningGuard validates that absPath resides within this guard's root and returns g.
func (g *WorkspaceGuard) OwningGuard(absPath string) (*WorkspaceGuard, error) {
	if _, err := g.Resolve(absPath, ResolveOpts{AllowRoot: true}); err != nil {
		return nil, err
	}
	return g, nil
}

// ReadOnlyRootGuard confines read-only lookups (extra build roots, Arduino15 packages)
// to an explicitly authorized canonical directory root.
type ReadOnlyRootGuard struct {
	rootGuard
}

// NewWorkspaceGuard creates a WorkspaceGuard rooted at the canonicalized root directory.
func NewWorkspaceGuard(root string) (*WorkspaceGuard, error) {
	rg, err := newRootGuard(root)
	if err != nil {
		return nil, err
	}
	return &WorkspaceGuard{rootGuard: rg}, nil
}

// NewReadOnlyRootGuard creates a ReadOnlyRootGuard rooted at the canonicalized root directory.
func NewReadOnlyRootGuard(root string) (*ReadOnlyRootGuard, error) {
	rg, err := newRootGuard(root)
	if err != nil {
		return nil, err
	}
	return &ReadOnlyRootGuard{rootGuard: rg}, nil
}

func newRootGuard(root string) (rootGuard, error) {
	if root == "" {
		return rootGuard{}, domain.NewError(
			domain.ErrValidation,
			"root directory path must not be empty",
			"Configure a valid local directory path as the root.",
		)
	}
	if hasInvalidPathChars(root) {
		return rootGuard{}, domain.NewError(
			domain.ErrValidation,
			"root directory path contains invalid control characters",
			"Provide a clean local filesystem path without NUL or control characters.",
		)
	}
	if isUNCOrDevicePath(root) || isDisallowedVolume(root) {
		return rootGuard{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("UNC and device paths are not allowed as root: %q", root),
			"Use a local filesystem directory path.",
		)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return rootGuard{}, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to resolve absolute root path %q", root),
			"Provide an existing local directory path.",
			err,
		)
	}
	canonical, err := evalCanonicalPath(abs)
	if err != nil {
		return rootGuard{}, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("root directory %q does not exist or cannot be resolved", root),
			"Ensure the directory exists before initializing the guard.",
			err,
		)
	}
	canonical = filepath.Clean(canonical)
	info, err := os.Stat(canonical)
	if err != nil {
		return rootGuard{}, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to stat root directory %q", root),
			"Ensure the root directory exists and is accessible.",
			err,
		)
	}
	if !info.IsDir() {
		return rootGuard{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("root path %q is not a directory", root),
			"Provide a directory path as the root.",
		)
	}
	return rootGuard{canonicalRoot: canonical}, nil
}

// Root returns the canonical absolute root path.
func (g *rootGuard) Root() string {
	return g.canonicalRoot
}

// Resolve canonicalizes rawPath against the guard root, resolving the deepest existing
// ancestor via filepath.EvalSymlinks, verifying containment inside Root(), and enforcing opts.
func (g *rootGuard) Resolve(rawPath string, opts ResolveOpts) (string, error) {
	if opts.MustBeDir && opts.MustBeFile {
		return "", domain.NewError(
			domain.ErrValidation,
			"invalid resolve options: MustBeDir and MustBeFile cannot both be true",
			"Specify at most one type constraint.",
		)
	}
	if rawPath == "" {
		return "", domain.NewError(
			domain.ErrValidation,
			"path must not be empty",
			"Provide a valid path inside the allowed root directory.",
		)
	}
	if hasInvalidPathChars(rawPath) {
		return "", domain.NewError(
			domain.ErrValidation,
			"path contains NUL or control characters",
			"Remove control characters from the path.",
		)
	}
	if isUNCOrDevicePath(rawPath) || isDisallowedVolume(rawPath) {
		return "", domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("UNC and device paths are forbidden: %q", rawPath),
			"Provide a path inside the workspace root.",
		)
	}

	isAbs, rootPrefix, elems, err := splitRootAndElems(rawPath, g.canonicalRoot)
	if err != nil {
		return "", err
	}

	// Reject any '..' traversal segment upfront before touching the filesystem so neither
	// relative nor absolute paths can probe or escape outside the allowed root.
	for _, seg := range elems {
		if seg == ".." {
			return "", domain.NewError(
				domain.ErrWorkspaceEscape,
				fmt.Sprintf("path traversal '..' is forbidden: %q", rawPath),
				"Use a clean path without '..' segments inside the allowed root.",
			)
		}
	}

	cur := g.canonicalRoot
	if isAbs {
		if relElems, ok := stripCanonicalRootPrefix(g.canonicalRoot, rootPrefix, elems); ok {
			cur = g.canonicalRoot
			elems = relElems
		} else {
			cur = rootPrefix
		}
	}
	missingMode := false
	deepestExisting := ""

	for _, seg := range elems {
		if seg == "" || seg == "." {
			continue
		}
		if missingMode {
			cur = filepath.Join(cur, seg)
			continue
		}

		next := filepath.Join(cur, seg)
		fi, lstatErr := os.Lstat(next)
		if lstatErr == nil {
			if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				resolved, evalErr := evalCanonicalPath(next)
				if evalErr != nil {
					if !isWithinRoot(g.canonicalRoot, next) {
						return "", domain.NewError(
							domain.ErrWorkspaceEscape,
							fmt.Sprintf("path %q escapes allowed root", rawPath),
							"All paths must stay within the allowed root directory.",
						)
					}
					// Entry exists inside the root (e.g., dangling symlink or broken NTFS junction)
					// but cannot be resolved to a valid canonical target inside the root.
					return "", domain.WrapError(
						domain.ErrWorkspaceEscape,
						fmt.Sprintf("path %q traverses an unresolvable or dangling link", rawPath),
						"Remove broken symlinks/junctions or provide a direct path inside the root.",
						evalErr,
					)
				}
				cur = filepath.Clean(resolved)
				deepestExisting = ""
				continue
			}
			cur = next
			deepestExisting = next
			continue
		}

		if errors.Is(lstatErr, os.ErrNotExist) {
			if deepestExisting != "" {
				resolved, evalErr := evalCanonicalPath(deepestExisting)
				if evalErr != nil {
					if !isWithinRoot(g.canonicalRoot, deepestExisting) {
						return "", domain.NewError(
							domain.ErrWorkspaceEscape,
							fmt.Sprintf("path %q escapes allowed root", rawPath),
							"All paths must stay within the allowed root directory.",
						)
					}
					return "", domain.WrapError(
						domain.ErrWorkspaceEscape,
						fmt.Sprintf("path %q traverses an unresolvable or dangling link", rawPath),
						"Remove broken symlinks/junctions or provide a direct path inside the root.",
						evalErr,
					)
				}
				cur = filepath.Clean(resolved)
				deepestExisting = ""
				next = filepath.Join(cur, seg)
			}
			missingMode = true
			cur = next
			continue
		}
		// Never leak file/directory metadata (including ENOTDIR or EACCES) for paths outside the root.
		if !isWithinRoot(g.canonicalRoot, next) {
			return "", domain.NewError(
				domain.ErrWorkspaceEscape,
				fmt.Sprintf("path %q escapes allowed root", rawPath),
				"All paths must stay within the allowed root directory.",
			)
		}
		if isNotDirErr(lstatErr) {
			return "", domain.WrapError(
				domain.ErrValidation,
				fmt.Sprintf("ancestor component of %q is not a directory", rawPath),
				"Verify the directory structure of the supplied path.",
				lstatErr,
			)
		}
		return "", domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to inspect path %q", rawPath),
			"Verify path permissions and existence.",
			lstatErr,
		)
	}

	if deepestExisting != "" {
		resolved, evalErr := evalCanonicalPath(deepestExisting)
		if evalErr != nil {
			if !isWithinRoot(g.canonicalRoot, deepestExisting) {
				return "", domain.NewError(
					domain.ErrWorkspaceEscape,
					fmt.Sprintf("path %q escapes allowed root", rawPath),
					"All paths must stay within the allowed root directory.",
				)
			}
			return "", domain.WrapError(
				domain.ErrWorkspaceEscape,
				fmt.Sprintf("path %q traverses an unresolvable or dangling link", rawPath),
				"Remove broken symlinks/junctions or provide a direct path inside the root.",
				evalErr,
			)
		}
		cur = filepath.Clean(resolved)
	}

	cur = filepath.Clean(cur)
	if !isWithinRoot(g.canonicalRoot, cur) {
		return "", domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("resolved path escapes allowed root: %q", rawPath),
			"Use a path contained within the workspace or configured extra build roots.",
		)
	}

	if !opts.AllowRoot && isSamePath(g.canonicalRoot, cur) {
		return "", domain.NewError(
			domain.ErrValidation,
			"path resolves to the root directory itself, which is not permitted for this operation",
			"Provide a subdirectory or file path within the root.",
		)
	}

	if opts.MustExist || opts.MustBeDir || opts.MustBeFile {
		fi, statErr := os.Stat(cur)
		if statErr != nil {
			return "", domain.WrapError(
				domain.ErrValidation,
				fmt.Sprintf("path does not exist or is inaccessible: %q", rawPath),
				"Verify that the target path exists inside the workspace.",
				statErr,
			)
		}
		if opts.MustBeDir && !fi.IsDir() {
			return "", domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("path is not a directory: %q", rawPath),
				"Provide a directory path.",
			)
		}
		if opts.MustBeFile && !fi.Mode().IsRegular() {
			return "", domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("path is not a regular file: %q", rawPath),
				"Provide a regular file path.",
			)
		}
	}

	return cur, nil
}

// Rel returns the relative path of absPath from Root(), after verifying confinement.
func (g *rootGuard) Rel(absPath string) (string, error) {
	resolved, err := g.Resolve(absPath, ResolveOpts{AllowRoot: true})
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(g.canonicalRoot, resolved)
	if err != nil {
		return "", domain.WrapError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("failed to compute relative path for %q", absPath),
			"Ensure the path resides inside the allowed root.",
			err,
		)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("path %q escapes allowed root", absPath),
			"Ensure the path resides inside the allowed root.",
		)
	}
	return rel, nil
}

// DefaultBuildPath computes the deterministic workspace-confined managed build directory
// for sketchAbsPath: <owning-workspace>/.arduino-mcp/build/<sha256-prefix-16>.
func DefaultBuildPath(guard PathGuard, sketchAbsPath string) (string, error) {
	if guard == nil {
		return "", domain.NewError(domain.ErrValidation, "path guard must not be nil", "")
	}
	targetGuard := guard
	if wr, ok := guard.(WorkspaceResolver); ok {
		owner, err := wr.OwningGuard(sketchAbsPath)
		if err != nil {
			return "", err
		}
		targetGuard = owner
	}
	rel, err := targetGuard.Rel(sketchAbsPath)
	if err != nil {
		return "", err
	}
	normalized := filepath.ToSlash(filepath.Clean(rel))
	sum := sha256.Sum256([]byte(normalized))
	hashPrefix := hex.EncodeToString(sum[:])[:16]
	return targetGuard.Resolve(filepath.Join(".arduino-mcp", "build", hashPrefix), ResolveOpts{})
}

// ParseExtraBuildRoots parses an OS path-list separated string (such as
// ARDUINO_MCP_EXTRA_BUILD_ROOTS) into deduplicated ReadOnlyRootGuard instances.
func ParseExtraBuildRoots(envVal string) ([]*ReadOnlyRootGuard, error) {
	if strings.TrimSpace(envVal) == "" {
		return nil, nil
	}
	entries := filepath.SplitList(envVal)
	seen := make(map[string]struct{}, len(entries))
	result := make([]*ReadOnlyRootGuard, 0, len(entries))
	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		g, err := NewReadOnlyRootGuard(trimmed)
		if err != nil {
			return nil, err
		}
		key := dedupeKey(g.Root())
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, g)
	}
	return result, nil
}

func isUNCOrDevicePath(p string) bool {
	if len(p) >= 2 && isPathSep(p[0]) && isPathSep(p[1]) {
		return true
	}
	if len(p) >= 3 && isPathSep(p[0]) && p[1] == '?' && p[2] == '?' && (len(p) == 3 || isPathSep(p[3])) {
		return true
	}
	return false
}

func isPathSep(c byte) bool {
	return c == '\\' || c == '/'
}

func hasInvalidPathChars(p string) bool {
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}
