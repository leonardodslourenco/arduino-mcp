package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

const (
	// ManifestFilename is the workspace-confined build manifest sidecar filename.
	ManifestFilename = ".arduino-mcp-manifest.json"
	// ManifestSchemaVersion is the supported build manifest schema version.
	ManifestSchemaVersion = 1
	// MaxELFBytes caps ELF binary inspection and hashing at 64 MiB.
	MaxELFBytes = 64 * 1024 * 1024

	// DefaultMaxSourceFiles is the default maximum number of tracked sketch source files.
	DefaultMaxSourceFiles = 4096

	maxManifestBytes   = 4 * 1024 * 1024
	maxSourceFileBytes = 16 * 1024 * 1024
	sourceCopyBufSize  = 32 * 1024
)

var elfMagic = []byte{0x7f, 'E', 'L', 'F'}

var skippedSketchDirs = map[string]struct{}{
	".git":         {},
	".arduino-mcp": {},
	"build":        {},
}

var trackedSourceExts = map[string]struct{}{
	".ino": {},
	".c":   {},
	".cpp": {},
	".cc":  {},
	".cxx": {},
	".h":   {},
	".hpp": {},
	".hh":  {},
	".s":   {},
}

var trackedExactFiles = map[string]struct{}{
	"sketch.yaml":      {},
	"partitions.csv":   {},
	"boards.local.txt": {},
}

// FreshnessStatus describes the cryptographic or timestamp freshness state of an ELF artifact.
type FreshnessStatus string

const (
	FreshnessFresh                FreshnessStatus = "fresh"
	FreshnessUnverifiedMtimeOnly  FreshnessStatus = "unverified_mtime_only"
	FreshnessStaleSourcesModified FreshnessStatus = "stale_sources_modified"
	FreshnessStaleELFMismatch     FreshnessStatus = "stale_elf_mismatch"
	FreshnessStaleFQBNMismatch    FreshnessStatus = "stale_fqbn_mismatch"
)

// IsStale reports whether the freshness status indicates a verified stale or mismatched ELF.
func (s FreshnessStatus) IsStale() bool {
	switch s {
	case FreshnessStaleSourcesModified, FreshnessStaleELFMismatch, FreshnessStaleFQBNMismatch:
		return true
	default:
		return false
	}
}

// SourceFileDigest stores cryptographic and timestamp metadata for one tracked sketch source file.
type SourceFileDigest struct {
	RelPath string `json:"rel_path"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	MtimeNS int64  `json:"mtime_ns"`
}

// BuildManifest is stored atomically at <build_path>/.arduino-mcp-manifest.json.
type BuildManifest struct {
	SchemaVersion int                `json:"schema_version"`
	SketchRelPath string             `json:"sketch_rel_path"`
	FQBN          string             `json:"fqbn"`
	ELFRelPath    string             `json:"elf_rel_path"`
	ELFSHA256     string             `json:"elf_sha256"`
	ELFSizeBytes  int64              `json:"elf_size_bytes"`
	CompilerPath  string             `json:"compiler_path,omitempty"`
	BuiltAtUTC    time.Time          `json:"built_at_utc"`
	Sources       []SourceFileDigest `json:"sources"`
}

// RecordManifestRequest describes the inputs for persisting a build manifest after compilation.
type RecordManifestRequest struct {
	SketchDir    string
	BuildPath    string
	ELFPath      string
	FQBN         string
	CompilerPath string
}

// ResolveELFRequest describes the inputs for locating and checking freshness of an ELF artifact.
type ResolveELFRequest struct {
	SketchDir string
	BuildPath string
	ELFPath   string
	FQBN      string
}

// ELFResolution contains the validated ELF metadata and freshness verdict.
type ELFResolution struct {
	ELFPath       string          `json:"elf_path"`
	BuildPath     string          `json:"build_path"`
	ELFSHA256     string          `json:"elf_sha256"`
	ELFSizeBytes  int64           `json:"elf_size_bytes"`
	CompilerPath  string          `json:"compiler_path,omitempty"`
	ManifestFQBN  string          `json:"manifest_fqbn,omitempty"`
	Freshness     FreshnessStatus `json:"freshness"`
	ModifiedFiles []string        `json:"modified_files,omitempty"`
	AddedFiles    []string        `json:"added_files,omitempty"`
	DeletedFiles  []string        `json:"deleted_files,omitempty"`
	Warning       string          `json:"warning,omitempty"`
}

// ElfArtifactResolver manages build manifests and ELF freshness checks.
type ElfArtifactResolver interface {
	RecordManifest(ctx context.Context, req RecordManifestRequest) (*BuildManifest, error)
	Resolve(ctx context.Context, req ResolveELFRequest) (*ELFResolution, error)
}

// ResolverOption configures optional Resolver parameters.
type ResolverOption func(*Resolver)

// WithMaxSourceFiles overrides DefaultMaxSourceFiles when n > 0.
func WithMaxSourceFiles(n int) ResolverOption {
	return func(r *Resolver) {
		if n > 0 {
			r.maxSourceFiles = n
		}
	}
}

// Resolver implements ElfArtifactResolver with workspace confinement and optional
// read-only external build roots.
type Resolver struct {
	workspace      fsguard.WorkspaceResolver
	extraRoots     []*fsguard.ReadOnlyRootGuard
	clock          domain.Clock
	maxSourceFiles int
}

// NewResolver constructs a Resolver bound to workspace and optional read-only extraRoots.
func NewResolver(workspace fsguard.WorkspaceResolver, extraRoots []*fsguard.ReadOnlyRootGuard, clock domain.Clock, opts ...ResolverOption) *Resolver {
	if clock == nil {
		clock = domain.RealClock{}
	}
	rootsCopy := make([]*fsguard.ReadOnlyRootGuard, 0, len(extraRoots))
	for _, r := range extraRoots {
		if r != nil {
			rootsCopy = append(rootsCopy, r)
		}
	}
	res := &Resolver{
		workspace:      workspace,
		extraRoots:     rootsCopy,
		clock:          clock,
		maxSourceFiles: DefaultMaxSourceFiles,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(res)
		}
	}
	return res
}

// RecordManifest validates the ELF binary, hashes sketch sources, and atomically writes
// .arduino-mcp-manifest.json strictly inside WorkspaceGuard.
func (r *Resolver) RecordManifest(ctx context.Context, req RecordManifestRequest) (*BuildManifest, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, domain.WrapError(domain.ErrInternal, "manifest recording canceled", "", err)
	}
	if r.workspace == nil {
		return nil, domain.NewError(domain.ErrInternal, "workspace guard is not configured", "")
	}
	if err := fsguard.ValidateFQBN(req.FQBN); err != nil {
		return nil, err
	}

	sketchAbs, err := r.workspace.Resolve(req.SketchDir, fsguard.ResolveOpts{
		MustExist: true,
		MustBeDir: true,
		AllowRoot: true,
	})
	if err != nil {
		return nil, err
	}
	sketchOwner, err := r.workspace.OwningGuard(sketchAbs)
	if err != nil {
		return nil, err
	}

	var (
		buildAbs   string
		buildOwner *fsguard.WorkspaceGuard
	)
	if req.BuildPath == "" {
		defaultBuild, defErr := fsguard.DefaultBuildPath(sketchOwner, sketchAbs)
		if defErr != nil {
			return nil, defErr
		}
		buildAbs, err = sketchOwner.Resolve(defaultBuild, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
		})
		if err != nil {
			return nil, err
		}
		buildOwner = sketchOwner
	} else {
		buildAbs, err = r.workspace.Resolve(req.BuildPath, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
		})
		if err != nil {
			return nil, err
		}
		buildOwner, err = r.workspace.OwningGuard(buildAbs)
		if err != nil {
			return nil, err
		}
	}

	var elfAbs string
	if req.ELFPath != "" {
		elfAbs, err = buildOwner.Resolve(req.ELFPath, fsguard.ResolveOpts{})
		if err != nil {
			return nil, err
		}
		if err := verifyELFRegularFile(elfAbs); err != nil {
			return nil, err
		}
	} else {
		elfAbs, err = discoverELF(buildOwner, buildAbs, filepath.Base(sketchAbs))
		if err != nil {
			return nil, err
		}
	}

	if _, err := buildOwner.Rel(elfAbs); err != nil {
		return nil, err
	}

	elfDigest, elfSize, _, err := validateAndHashELF(elfAbs)
	if err != nil {
		return nil, err
	}

	sources, err := scanSketchSources(ctx, sketchOwner, sketchAbs, r.maxSourceFiles, true)
	if err != nil {
		return nil, err
	}

	sketchRel, err := sketchOwner.Rel(sketchAbs)
	if err != nil {
		return nil, err
	}
	elfRel, err := filepath.Rel(buildAbs, elfAbs)
	if err != nil {
		elfRel = filepath.Base(elfAbs)
	}

	manifest := &BuildManifest{
		SchemaVersion: ManifestSchemaVersion,
		SketchRelPath: filepath.ToSlash(sketchRel),
		FQBN:          req.FQBN,
		ELFRelPath:    filepath.ToSlash(elfRel),
		ELFSHA256:     elfDigest,
		ELFSizeBytes:  elfSize,
		CompilerPath:  req.CompilerPath,
		BuiltAtUTC:    r.clock.Now().UTC(),
		Sources:       sources,
	}

	if _, err := buildOwner.Rel(buildAbs); err != nil {
		return nil, err
	}
	expected := filepath.Join(buildAbs, ManifestFilename)
	if _, err := validateManifestPathEntry(expected); err != nil {
		return nil, err
	}
	if err := writeManifestAtomic(buildAbs, expected, manifest); err != nil {
		return nil, err
	}

	return manifest, nil
}

// Resolve locates and validates the target ELF binary (in WorkspaceGuard or opt-in
// ReadOnlyRootGuard extraRoots) and determines its freshness relative to SketchDir.
func (r *Resolver) Resolve(ctx context.Context, req ResolveELFRequest) (*ELFResolution, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, domain.WrapError(domain.ErrInternal, "ELF resolution canceled", "", err)
	}
	if r.workspace == nil {
		return nil, domain.NewError(domain.ErrInternal, "workspace guard is not configured", "")
	}
	if req.FQBN != "" {
		if err := fsguard.ValidateFQBN(req.FQBN); err != nil {
			return nil, err
		}
	}

	sketchAbs, err := r.workspace.Resolve(req.SketchDir, fsguard.ResolveOpts{
		MustExist: true,
		MustBeDir: true,
		AllowRoot: true,
	})
	if err != nil {
		return nil, err
	}
	sketchOwner, err := r.workspace.OwningGuard(sketchAbs)
	if err != nil {
		return nil, err
	}

	var (
		buildAbs   string
		elfAbs     string
		elfGuard   fsguard.PathGuard
		buildGuard fsguard.PathGuard
	)

	if req.ELFPath != "" {
		if req.BuildPath != "" {
			buildAbs, buildGuard, err = r.resolveReadPath(req.BuildPath, fsguard.ResolveOpts{
				MustExist: true,
				MustBeDir: true,
			}, true)
			if err != nil {
				return nil, err
			}
			elfAbs, elfGuard, err = r.resolveExplicitELF(req.ELFPath, buildGuard)
			if err != nil {
				return nil, err
			}
		} else {
			elfAbs, elfGuard, err = r.resolveExplicitELF(req.ELFPath, sketchOwner)
			if err != nil {
				return nil, err
			}
			buildGuard = elfGuard
			buildAbs, err = buildGuard.Resolve(filepath.Dir(elfAbs), fsguard.ResolveOpts{
				MustExist: true,
				MustBeDir: true,
				AllowRoot: true,
			})
			if err != nil {
				return nil, err
			}
		}
		if err := verifyELFRegularFile(elfAbs); err != nil {
			return nil, err
		}
	} else {
		if req.BuildPath != "" {
			buildAbs, buildGuard, err = r.resolveReadPath(req.BuildPath, fsguard.ResolveOpts{
				MustExist: true,
				MustBeDir: true,
			}, true)
			if err != nil {
				return nil, err
			}
		} else {
			defaultBuild, defErr := fsguard.DefaultBuildPath(sketchOwner, sketchAbs)
			if defErr != nil {
				return nil, defErr
			}
			if _, statErr := os.Stat(defaultBuild); errors.Is(statErr, os.ErrNotExist) {
				return nil, domain.NewError(
					domain.ErrELFNotFound,
					fmt.Sprintf("default build directory does not exist: %q", defaultBuild),
					"Run sketch_compile first or provide an explicit build_path / elf_path.",
				)
			}
			buildAbs, err = sketchOwner.Resolve(defaultBuild, fsguard.ResolveOpts{
				MustExist: true,
				MustBeDir: true,
			})
			if err != nil {
				return nil, err
			}
			buildGuard = sketchOwner
		}

		elfAbs, err = discoverELF(buildGuard, buildAbs, filepath.Base(sketchAbs))
		if err != nil {
			return nil, err
		}
	}

	elfDigest, elfSize, elfMtimeNS, err := validateAndHashELF(elfAbs)
	if err != nil {
		return nil, err
	}

	res := &ELFResolution{
		ELFPath:      elfAbs,
		BuildPath:    buildAbs,
		ELFSHA256:    elfDigest,
		ELFSizeBytes: elfSize,
	}

	if _, err := buildGuard.Rel(buildAbs); err != nil {
		return nil, err
	}

	manifest, found, err := readManifest(buildAbs)
	if err != nil {
		return nil, err
	}

	if !found {
		currentSources, scanErr := scanSketchSources(ctx, sketchOwner, sketchAbs, r.maxSourceFiles, false)
		if scanErr != nil {
			return nil, scanErr
		}
		modified := make([]string, 0)
		for _, src := range currentSources {
			if src.MtimeNS > elfMtimeNS {
				modified = append(modified, src.RelPath)
			}
		}
		sort.Strings(modified)
		if len(modified) > 0 {
			res.Freshness = FreshnessStaleSourcesModified
			res.ModifiedFiles = modified
			return res, nil
		}
		res.Freshness = FreshnessUnverifiedMtimeOnly
		res.Warning = "No .arduino-mcp-manifest.json found in build directory; freshness was checked using file modification timestamps only. Recompile via sketch_compile for cryptographic freshness verification."
		return res, nil
	}

	res.CompilerPath = manifest.CompilerPath
	res.ManifestFQBN = manifest.FQBN

	if !strings.EqualFold(elfDigest, manifest.ELFSHA256) {
		res.Freshness = FreshnessStaleELFMismatch
		return res, nil
	}
	if req.FQBN != "" && manifest.FQBN != "" && req.FQBN != manifest.FQBN {
		res.Freshness = FreshnessStaleFQBNMismatch
		return res, nil
	}

	currentSources, err := scanSketchSources(ctx, sketchOwner, sketchAbs, r.maxSourceFiles, true)
	if err != nil {
		return nil, err
	}

	modified, added, deleted := diffSources(manifest.Sources, currentSources)
	if len(modified) > 0 || len(added) > 0 || len(deleted) > 0 {
		res.Freshness = FreshnessStaleSourcesModified
		res.ModifiedFiles = modified
		res.AddedFiles = added
		res.DeletedFiles = deleted
		return res, nil
	}

	res.Freshness = FreshnessFresh
	return res, nil
}

func (r *Resolver) resolveExplicitELF(rawELFPath string, preferredGuard fsguard.PathGuard) (string, fsguard.PathGuard, error) {
	if preferredGuard != nil {
		if resolved, err := preferredGuard.Resolve(rawELFPath, fsguard.ResolveOpts{}); err == nil {
			return resolved, preferredGuard, nil
		} else if domain.IsCode(err, domain.ErrWorkspaceEscape) {
			// Block symlinks or traversals that originate inside preferredGuard (including
			// through symlinked/aliased parent directories) and escape to another root.
			if isOwnedByPreferredGuard(preferredGuard, rawELFPath) {
				return "", nil, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", nil, err
		}
	}
	return r.resolveReadPath(rawELFPath, fsguard.ResolveOpts{}, false)
}

func (r *Resolver) resolveReadPath(rawPath string, opts fsguard.ResolveOpts, allowExtraRootSelf bool) (string, fsguard.PathGuard, error) {
	wsResolved, wsErr := r.workspace.Resolve(rawPath, opts)
	if wsErr == nil {
		owner, ownerErr := r.workspace.OwningGuard(wsResolved)
		if ownerErr != nil {
			return "", nil, ownerErr
		}
		return wsResolved, owner, nil
	}
	if !domain.IsCode(wsErr, domain.ErrWorkspaceEscape) {
		return "", nil, wsErr
	}

	extraOpts := opts
	if allowExtraRootSelf {
		extraOpts.AllowRoot = true
	}
	for _, extra := range r.extraRoots {
		resolved, err := extra.Resolve(rawPath, extraOpts)
		if err == nil {
			return resolved, extra, nil
		}
		if !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			return "", nil, err
		}
	}
	return "", nil, wsErr
}

func isOwnedByPreferredGuard(preferredGuard fsguard.PathGuard, rawPath string) bool {
	if !filepath.IsAbs(rawPath) {
		return true
	}
	if containsDotDotSegment(rawPath) {
		return true
	}
	if isLexicallyWithin(preferredGuard.Root(), rawPath) {
		return true
	}
	dir := filepath.Dir(filepath.Clean(rawPath))
	for {
		if _, err := preferredGuard.Resolve(dir, fsguard.ResolveOpts{AllowRoot: true}); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

func containsDotDotSegment(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isLexicallyWithin(root, target string) bool {
	if !filepath.IsAbs(target) {
		return false
	}
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	if runtime.GOOS == "windows" {
		cleanRoot = strings.ToLower(cleanRoot)
		cleanTarget = strings.ToLower(cleanTarget)
	}
	if cleanRoot == cleanTarget {
		return true
	}
	prefix := cleanRoot
	if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
	}
	return strings.HasPrefix(cleanTarget, prefix)
}

func discoverELF(guard fsguard.PathGuard, buildAbs, sketchName string) (string, error) {
	entries, err := os.ReadDir(buildAbs)
	if err != nil {
		return "", domain.WrapError(
			domain.ErrELFNotFound,
			fmt.Sprintf("failed to inspect build directory %q", buildAbs),
			"Verify the build directory exists and is readable.",
			err,
		)
	}

	candidates := make([]string, 0)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.EqualFold(filepath.Ext(name), ".elf") {
			continue
		}
		resolved, resErr := guard.Resolve(filepath.Join(buildAbs, name), fsguard.ResolveOpts{
			MustExist:  true,
			MustBeFile: true,
		})
		if resErr != nil {
			if domain.IsCode(resErr, domain.ErrWorkspaceEscape) {
				return "", resErr
			}
			continue
		}
		candidates = append(candidates, resolved)
	}

	sort.Strings(candidates)
	if len(candidates) == 0 {
		return "", domain.NewError(
			domain.ErrELFNotFound,
			fmt.Sprintf("no .elf file found in build directory %q", buildAbs),
			"Compile the sketch first via sketch_compile or provide an explicit elf_path.",
		)
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}

	preferredNames := []string{
		sketchName + ".ino.elf",
		sketchName + ".elf",
	}
	for _, want := range preferredNames {
		for _, cand := range candidates {
			if filepath.Base(cand) == want {
				return cand, nil
			}
		}
		for _, cand := range candidates {
			if strings.EqualFold(filepath.Base(cand), want) {
				return cand, nil
			}
		}
	}

	names := make([]string, 0, len(candidates))
	for _, cand := range candidates {
		names = append(names, filepath.Base(cand))
	}
	return "", domain.NewError(
		domain.ErrValidation,
		fmt.Sprintf("multiple .elf files found in %q and none uniquely match sketch %q", buildAbs, sketchName),
		"Specify elf_path explicitly to select the target ELF binary.",
	).WithDetails(map[string]any{"candidates": names})
}

func verifyELFRegularFile(elfAbs string) error {
	fi, err := os.Stat(elfAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.WrapError(
				domain.ErrELFNotFound,
				fmt.Sprintf("ELF file not found: %q", elfAbs),
				"Compile the sketch first via sketch_compile or verify elf_path.",
				err,
			)
		}
		return domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to inspect ELF file %q", elfAbs),
			"Verify file permissions and path validity.",
			err,
		)
	}
	if !fi.Mode().IsRegular() {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ELF path is not a regular file: %q", elfAbs),
			"Provide a regular .elf binary file.",
		)
	}
	return nil
}

func validateAndHashELF(elfAbs string) (string, int64, int64, error) {
	root, err := os.OpenRoot(filepath.Dir(elfAbs))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", 0, 0, domain.WrapError(
				domain.ErrELFNotFound,
				fmt.Sprintf("ELF file not found: %q", elfAbs),
				"Compile the sketch or verify elf_path.",
				err,
			)
		}
		return "", 0, 0, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to open ELF directory for %q", elfAbs),
			"Verify file permissions.",
			err,
		)
	}
	defer root.Close()

	f, err := openRootRegularNonBlock(root, filepath.Base(elfAbs))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", 0, 0, domain.WrapError(
				domain.ErrELFNotFound,
				fmt.Sprintf("ELF file not found: %q", elfAbs),
				"Compile the sketch or verify elf_path.",
				err,
			)
		}
		return "", 0, 0, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to open ELF file %q", elfAbs),
			"Verify file permissions.",
			err,
		)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return "", 0, 0, domain.WrapError(domain.ErrValidation, "failed to stat ELF file", "", err)
	}
	if !fi.Mode().IsRegular() {
		return "", 0, 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ELF path is not a regular file: %q", elfAbs),
			"Provide a regular .elf binary file.",
		)
	}
	if fi.Size() <= 0 {
		return "", 0, 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ELF file is empty: %q", elfAbs),
			"Recompile the sketch to generate a valid .elf binary.",
		)
	}
	if fi.Size() > MaxELFBytes {
		return "", 0, 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ELF file exceeds maximum allowed size of %d bytes (%d bytes)", MaxELFBytes, fi.Size()),
			"Verify that elf_path points to the compiled firmware ELF binary.",
		)
	}

	header := make([]byte, len(elfMagic))
	if _, err := io.ReadFull(f, header); err != nil {
		return "", 0, 0, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("ELF file %q is truncated or unreadable", elfAbs),
			"Recompile the sketch to regenerate the .elf binary.",
			err,
		)
	}
	if !bytes.Equal(header, elfMagic) {
		return "", 0, 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("file %q does not have a valid ELF magic header", elfAbs),
			"Verify elf_path points to a compiled .elf binary rather than a .bin or text file.",
		)
	}

	h := sha256.New()
	_, _ = h.Write(header)
	copied, err := io.Copy(h, io.LimitReader(f, MaxELFBytes-int64(len(elfMagic))+1))
	if err != nil {
		return "", 0, 0, domain.WrapError(domain.ErrValidation, "failed to hash ELF file", "", err)
	}
	totalBytes := int64(len(header)) + copied
	if totalBytes > MaxELFBytes {
		return "", 0, 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("ELF file grew past maximum allowed size of %d bytes", MaxELFBytes),
			"Wait for compilation to complete before resolving the ELF.",
		)
	}

	return hex.EncodeToString(h.Sum(nil)), totalBytes, fi.ModTime().UnixNano(), nil
}

func scanSketchSources(ctx context.Context, workspace *fsguard.WorkspaceGuard, sketchAbs string, maxFiles int, hashContents bool) ([]SourceFileDigest, error) {
	type sourceCandidate struct {
		relPath    string
		targetPath string
		isLink     bool
		entry      fs.DirEntry
	}
	candidates := make([]sourceCandidate, 0)

	err := filepath.WalkDir(sketchAbs, func(path string, d fs.DirEntry, walkErr error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if walkErr != nil {
			return walkErr
		}
		if path == sketchAbs {
			return nil
		}

		name := d.Name()
		if d.IsDir() {
			if _, skip := skippedSketchDirs[name]; skip {
				return filepath.SkipDir
			}
			if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				return filepath.SkipDir
			}
			return nil
		}

		if !isTrackedSourceFile(name) {
			return nil
		}

		targetPath := path
		isLink := false
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			isLink = true
			resolved, resErr := workspace.Resolve(path, fsguard.ResolveOpts{
				MustExist:  true,
				MustBeFile: true,
			})
			if resErr != nil {
				// Skip symlinks/reparse points escaping the workspace, broken links, or directories.
				return nil
			}
			targetPath = resolved
		} else if !d.Type().IsRegular() {
			return nil
		}

		if len(candidates) >= maxFiles {
			return domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("sketch exceeds maximum tracked source file count of %d", maxFiles),
				"Exclude generated or vendor directories from the sketch folder.",
			)
		}

		rel, relErr := filepath.Rel(sketchAbs, path)
		if relErr != nil {
			return relErr
		}
		candidates = append(candidates, sourceCandidate{
			relPath:    filepath.ToSlash(rel),
			targetPath: targetPath,
			isLink:     isLink,
			entry:      d,
		})
		return nil
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, domain.WrapError(domain.ErrInternal, "sketch source scan canceled", "", err)
		}
		if _, ok := domain.AsDoctorError(err); ok {
			return nil, err
		}
		return nil, domain.WrapError(domain.ErrValidation, "failed to scan sketch source files", "", err)
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].relPath < candidates[j].relPath
	})

	digests := make([]SourceFileDigest, 0, len(candidates))
	if !hashContents {
		for _, cand := range candidates {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, domain.WrapError(domain.ErrInternal, "sketch source scan canceled", "", ctxErr)
			}
			var fi fs.FileInfo
			var infoErr error
			if cand.isLink {
				fi, infoErr = os.Stat(cand.targetPath)
			} else {
				fi, infoErr = cand.entry.Info()
			}
			if infoErr != nil {
				return nil, domain.WrapError(domain.ErrValidation, "failed to scan sketch source files", "", infoErr)
			}
			if !fi.Mode().IsRegular() {
				return nil, domain.NewError(domain.ErrValidation, fmt.Sprintf("source %q is not a regular file", cand.targetPath), "")
			}
			digests = append(digests, SourceFileDigest{
				RelPath: cand.relPath,
				Size:    fi.Size(),
				MtimeNS: fi.ModTime().UnixNano(),
			})
		}
		return digests, nil
	}

	h := sha256.New()
	copyBuf := make([]byte, sourceCopyBufSize)
	for _, cand := range candidates {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, domain.WrapError(domain.ErrInternal, "sketch source scan canceled", "", ctxErr)
		}
		digest, size, mtimeNS, hashErr := hashRegularFile(cand.targetPath, maxSourceFileBytes, h, copyBuf)
		if hashErr != nil {
			if _, ok := domain.AsDoctorError(hashErr); ok {
				return nil, hashErr
			}
			return nil, domain.WrapError(domain.ErrValidation, "failed to scan sketch source files", "", hashErr)
		}
		digests = append(digests, SourceFileDigest{
			RelPath: cand.relPath,
			SHA256:  digest,
			Size:    size,
			MtimeNS: mtimeNS,
		})
	}
	return digests, nil
}

func isTrackedSourceFile(filename string) bool {
	if _, ok := trackedExactFiles[filename]; ok {
		return true
	}
	ext := strings.ToLower(filepath.Ext(filename))
	_, ok := trackedSourceExts[ext]
	return ok
}

func hashRegularFile(path string, maxBytes int64, h hash.Hash, copyBuf []byte) (string, int64, int64, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return "", 0, 0, err
	}
	defer root.Close()

	f, err := openRootRegularNonBlock(root, filepath.Base(path))
	if err != nil {
		return "", 0, 0, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return "", 0, 0, err
	}
	if !fi.Mode().IsRegular() {
		return "", 0, 0, domain.NewError(domain.ErrValidation, fmt.Sprintf("source %q is not a regular file", path), "")
	}
	if fi.Size() > maxBytes {
		return "", 0, 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("source file %q exceeds %d bytes", filepath.Base(path), maxBytes),
			"Exclude large generated assets from sketch source extensions.",
		)
	}

	h.Reset()
	n, err := io.CopyBuffer(h, io.LimitReader(f, maxBytes+1), copyBuf)
	if err != nil {
		return "", 0, 0, err
	}
	if n > maxBytes {
		return "", 0, 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("source file %q grew past %d bytes", filepath.Base(path), maxBytes),
			"",
		)
	}
	return hex.EncodeToString(h.Sum(nil)), n, fi.ModTime().UnixNano(), nil
}

func validateManifestPathEntry(manifestPath string) (bool, error) {
	info, err := os.Lstat(manifestPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to inspect build manifest %q", manifestPath),
			"Verify build directory permissions and manifest path.",
			err,
		)
	}
	mode := info.Mode()
	if mode&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return true, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("build manifest path %q must not be a symlink or reparse point", manifestPath),
			"Remove the symlink or junction at .arduino-mcp-manifest.json and recompile.",
		)
	}
	if !mode.IsRegular() {
		return true, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("build manifest path %q is not a regular file", manifestPath),
			"Remove the non-regular entry at .arduino-mcp-manifest.json and recompile.",
		)
	}
	return true, nil
}

func writeManifestAtomic(buildAbs, manifestPath string, manifest *BuildManifest) error {
	expected := filepath.Join(filepath.Clean(buildAbs), ManifestFilename)
	if filepath.Clean(manifestPath) != expected {
		return domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("refusing to write manifest outside expected build path %q", expected),
			"Ensure .arduino-mcp-manifest.json is not redirected via symlink or reparse point.",
		)
	}

	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return domain.WrapError(domain.ErrInternal, "failed to serialize build manifest", "", err)
	}
	payload = append(payload, '\n')
	if len(payload) > maxManifestBytes {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("serialized build manifest exceeds maximum allowed size of %d bytes (%d bytes)", maxManifestBytes, len(payload)),
			"Reduce tracked sketch source files or metadata size inside the sketch directory.",
		)
	}

	tmpFile, err := os.CreateTemp(buildAbs, ".arduino-mcp-manifest-*.tmp")
	if err != nil {
		return domain.WrapError(domain.ErrInternal, "failed to create temporary manifest file", "", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(payload); err != nil {
		_ = tmpFile.Close()
		return domain.WrapError(domain.ErrInternal, "failed to write temporary manifest file", "", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return domain.WrapError(domain.ErrInternal, "failed to sync temporary manifest file", "", err)
	}
	if err := tmpFile.Close(); err != nil {
		return domain.WrapError(domain.ErrInternal, "failed to close temporary manifest file", "", err)
	}

	if _, err := validateManifestPathEntry(manifestPath); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, manifestPath); err != nil {
		return domain.WrapError(domain.ErrInternal, "failed to atomically persist build manifest", "", err)
	}
	cleanupTmp = false
	return nil
}

// ReadManifestFromRoot safely reads and validates a build manifest JSON file from
// relPath inside root using non-following, root-confined open semantics.
// Returns os.ErrNotExist when the target file does not exist.
func ReadManifestFromRoot(root *os.Root, relPath string) (*BuildManifest, error) {
	if root == nil {
		return nil, domain.NewError(
			domain.ErrValidation,
			"root handle must not be nil",
			"Open the directory with os.OpenRoot before calling ReadManifestFromRoot.",
		)
	}
	if relPath == "" || filepath.IsAbs(relPath) {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("build manifest relative path %q must be non-empty and relative", relPath),
			"Provide a relative path inside the opened root.",
		)
	}
	for i := 0; i < len(relPath); i++ {
		if relPath[i] < 0x20 || relPath[i] == 0x7f {
			return nil, domain.NewError(
				domain.ErrValidation,
				"build manifest relative path contains invalid control characters",
				"Provide a clean relative path.",
			)
		}
	}
	m, found, err := readManifestFromRoot(root, relPath, relPath)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, os.ErrNotExist
	}
	return m, nil
}

// ReadManifest safely reads and validates .arduino-mcp-manifest.json from buildAbs
// using root-confined open semantics and bounded reads.
func ReadManifest(buildAbs string) (*BuildManifest, bool, error) {
	return readManifest(buildAbs)
}

func readManifest(buildAbs string) (*BuildManifest, bool, error) {
	manifestPath := filepath.Join(buildAbs, ManifestFilename)
	root, err := os.OpenRoot(buildAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to open build directory for manifest %q", manifestPath),
			"Verify build directory permissions and manifest path.",
			err,
		)
	}
	defer root.Close()
	return readManifestFromRoot(root, ManifestFilename, manifestPath)
}

func readManifestFromRoot(root *os.Root, relPath, displayPath string) (*BuildManifest, bool, error) {
	linfo, err := root.Lstat(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to inspect build manifest %q", displayPath),
			"Verify build directory permissions and manifest path.",
			err,
		)
	}
	mode := linfo.Mode()
	if mode&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, false, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("build manifest path %q must not be a symlink or reparse point", displayPath),
			"Remove the symlink or junction at .arduino-mcp-manifest.json and recompile.",
		)
	}
	if !mode.IsRegular() {
		return nil, false, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("build manifest path %q is not a regular file", displayPath),
			"Remove the non-regular entry at .arduino-mcp-manifest.json and recompile.",
		)
	}

	f, err := fsguard.OpenRootRegularNoFollow(root, relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, domain.WrapError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("build manifest path %q failed safe root-confined open", displayPath),
			"Ensure .arduino-mcp-manifest.json is a regular file and not a symlink or reparse point.",
			err,
		)
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, false, domain.WrapError(domain.ErrValidation, "failed to stat build manifest", "", err)
	}
	if !finfo.Mode().IsRegular() {
		return nil, false, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("build manifest path %q is not a regular file", displayPath),
			"Remove the non-regular entry at .arduino-mcp-manifest.json and recompile.",
		)
	}
	if !os.SameFile(linfo, finfo) {
		return nil, false, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("build manifest path %q changed while opening", displayPath),
			"Ensure no concurrent process replaces .arduino-mcp-manifest.json during resolution.",
		)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil {
		return nil, false, domain.WrapError(domain.ErrValidation, "failed to read build manifest", "", err)
	}
	if len(data) > maxManifestBytes {
		return nil, false, domain.NewError(
			domain.ErrParseJSON,
			"build manifest exceeds maximum supported size",
			"Recompile the sketch via sketch_compile to regenerate .arduino-mcp-manifest.json.",
		)
	}

	var manifest BuildManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, false, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse .arduino-mcp-manifest.json",
			"Recompile the sketch via sketch_compile to regenerate a clean manifest.",
			err,
		)
	}
	if manifest.SchemaVersion != ManifestSchemaVersion {
		return nil, false, domain.NewError(
			domain.ErrParseJSON,
			fmt.Sprintf("unsupported manifest schema_version %d", manifest.SchemaVersion),
			"Recompile the sketch via sketch_compile to regenerate .arduino-mcp-manifest.json.",
		)
	}
	return &manifest, true, nil
}

func diffSources(recorded, current []SourceFileDigest) (modified, added, deleted []string) {
	recMap := make(map[string]SourceFileDigest, len(recorded))
	for _, s := range recorded {
		recMap[s.RelPath] = s
	}
	curMap := make(map[string]SourceFileDigest, len(current))
	for _, s := range current {
		curMap[s.RelPath] = s
	}

	for rel, cur := range curMap {
		prev, existed := recMap[rel]
		if !existed {
			added = append(added, rel)
			continue
		}
		if !strings.EqualFold(prev.SHA256, cur.SHA256) {
			modified = append(modified, rel)
		}
	}
	for rel := range recMap {
		if _, stillExists := curMap[rel]; !stillExists {
			deleted = append(deleted, rel)
		}
	}

	sort.Strings(modified)
	sort.Strings(added)
	sort.Strings(deleted)
	return modified, added, deleted
}
