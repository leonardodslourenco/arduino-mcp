package fsguard

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

// WorkspaceSet implements WorkspaceResolver over one or more canonical workspace roots.
// When unpinned, active roots may be atomically updated from MCP client roots/list responses.
type WorkspaceSet struct {
	mu     sync.RWMutex
	guards []*WorkspaceGuard // invariant: len >= 1
	source WorkspaceSource
	pinned bool
}

var _ WorkspaceResolver = (*WorkspaceSet)(nil)

// NewWorkspaceSet canonicalizes, deduplicates (preserving order), and validates one or more roots.
func NewWorkspaceSet(roots []string, source WorkspaceSource, pinned bool) (*WorkspaceSet, error) {
	seen := make(map[string]struct{}, len(roots))
	guards := make([]*WorkspaceGuard, 0, len(roots))
	for _, raw := range roots {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		g, err := NewWorkspaceGuard(trimmed)
		if err != nil {
			return nil, err
		}
		key := dedupeKey(g.Root())
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		guards = append(guards, g)
	}
	if len(guards) == 0 {
		return nil, domain.NewError(
			domain.ErrValidation,
			"at least one workspace root directory is required",
			"Provide a valid workspace directory via --workspace or ARDUINO_MCP_WORKSPACE.",
		)
	}
	return &WorkspaceSet{
		guards: guards,
		source: source,
		pinned: pinned,
	}, nil
}

func (s *WorkspaceSet) snapshotGuards() []*WorkspaceGuard {
	s.mu.RLock()
	cp := make([]*WorkspaceGuard, len(s.guards))
	copy(cp, s.guards)
	s.mu.RUnlock()
	return cp
}

// Root returns the primary (first) canonical workspace root.
func (s *WorkspaceSet) Root() string {
	s.mu.RLock()
	root := s.guards[0].Root()
	s.mu.RUnlock()
	return root
}

// Roots returns a fresh slice copy of all active canonical workspace roots.
func (s *WorkspaceSet) Roots() []string {
	s.mu.RLock()
	out := make([]string, len(s.guards))
	for i, g := range s.guards {
		out[i] = g.Root()
	}
	s.mu.RUnlock()
	return out
}

// Source returns the provenance of the currently active workspace roots.
func (s *WorkspaceSet) Source() WorkspaceSource {
	s.mu.RLock()
	src := s.source
	s.mu.RUnlock()
	return src
}

// IsPinned reports whether workspace roots are locked against dynamic MCP roots updates.
func (s *WorkspaceSet) IsPinned() bool {
	s.mu.RLock()
	pinned := s.pinned
	s.mu.RUnlock()
	return pinned
}

// OwningGuard returns the first WorkspaceGuard containing absPath.
func (s *WorkspaceSet) OwningGuard(absPath string) (*WorkspaceGuard, error) {
	guards := s.snapshotGuards()
	for _, g := range guards {
		if _, err := g.Resolve(absPath, ResolveOpts{AllowRoot: true}); err == nil {
			return g, nil
		} else if !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			return nil, err
		}
	}
	return nil, multiRootEscapeError(absPath)
}

// Rel computes absPath relative to its owning workspace root.
func (s *WorkspaceSet) Rel(absPath string) (string, error) {
	owner, err := s.OwningGuard(absPath)
	if err != nil {
		return "", err
	}
	return owner.Rel(absPath)
}

// Resolve resolves rawPath across the active workspace roots.
// Absolute paths match the first containing root (propagating non-escape validation errors).
// Relative paths search all roots in order when MustExist, MustBeDir, or MustBeFile is set
// (falling through only on os.ErrNotExist), and otherwise resolve strictly under Root().
func (s *WorkspaceSet) Resolve(rawPath string, opts ResolveOpts) (string, error) {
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
			"Provide a path inside one of the configured workspace roots.",
		)
	}

	guards := s.snapshotGuards()
	if isAbsInput(rawPath) {
		for _, g := range guards {
			resolved, err := g.Resolve(rawPath, opts)
			if err == nil {
				return resolved, nil
			}
			if !domain.IsCode(err, domain.ErrWorkspaceEscape) {
				return "", err
			}
		}
		return "", multiRootEscapeError(rawPath)
	}

	if opts.MustExist || opts.MustBeDir || opts.MustBeFile {
		var firstNotExistErr error
		for _, g := range guards {
			resolved, err := g.Resolve(rawPath, opts)
			if err == nil {
				return resolved, nil
			}
			if errors.Is(err, os.ErrNotExist) {
				if firstNotExistErr == nil {
					firstNotExistErr = err
				}
				continue
			}
			return "", err
		}
		if firstNotExistErr != nil {
			return "", firstNotExistErr
		}
		return "", multiRootEscapeError(rawPath)
	}

	return guards[0].Resolve(rawPath, opts)
}

// UpdateMCPRoots atomically replaces active roots on unpinned WorkspaceSets.
// Empty, invalid, or bare filesystem root entries are skipped (counting toward skipped).
// Duplicate canonical roots are ignored without incrementing skipped.
// If no valid roots remain, existing roots and source are preserved unchanged.
func (s *WorkspaceSet) UpdateMCPRoots(paths []string) (applied int, skipped int) {
	if s.IsPinned() {
		return 0, 0
	}

	seen := make(map[string]struct{}, len(paths))
	valid := make([]*WorkspaceGuard, 0, len(paths))
	for _, raw := range paths {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			skipped++
			continue
		}
		g, err := NewWorkspaceGuard(trimmed)
		if err != nil {
			skipped++
			continue
		}
		if isBareFilesystemRoot(g.Root()) {
			skipped++
			continue
		}
		key := dedupeKey(g.Root())
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		valid = append(valid, g)
	}

	if len(valid) == 0 {
		return 0, skipped
	}

	s.mu.Lock()
	if !s.pinned {
		s.guards = valid
		s.source = WorkspaceSourceMCPRoots
		applied = len(valid)
	}
	s.mu.Unlock()
	return applied, skipped
}

func multiRootEscapeError(rawPath string) error {
	return domain.NewError(
		domain.ErrWorkspaceEscape,
		fmt.Sprintf("path %q is outside allowed workspace roots", rawPath),
		"Provide a path inside one of the configured workspace roots, or configure additional roots with --workspace or ARDUINO_MCP_WORKSPACE.",
	)
}
