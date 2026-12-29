package memreport

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

var (
	flashOutRegex = regexp.MustCompile(`(?i)Sketch uses\s+([0-9,]+)\s+bytes(?:\s+\(\d+%\))?\s+of program storage space\.\s+Maximum is\s+([0-9,]+)\s+bytes`)
	ramOutRegex   = regexp.MustCompile(`(?i)Global variables use\s+([0-9,]+)\s+bytes(?:\s+\(\d+%\))?\s+of dynamic memory(?:,\s+leaving\s+[0-9,]+\s+bytes\s+for local variables)?\.\s+Maximum is\s+([0-9,]+)\s+bytes`)
)

const (
	// SnapshotFilename is the sidecar filename persisted inside build_path.
	SnapshotFilename = ".arduino-mcp-memory.json"
	// SnapshotSchemaVersion is the supported memory snapshot schema version.
	SnapshotSchemaVersion = 1
	// DefaultWarnPct is the default utilization percentage warning threshold.
	DefaultWarnPct = 80.0
	// DefaultCriticalPct is the default utilization percentage critical threshold.
	DefaultCriticalPct = 90.0

	maxSnapshotBytes      = 1 * 1024 * 1024
	maxPersistedUsedPct   = 1e6
	compilerOutTailWindow = 16 * 1024
)

// Status represents threshold health for Flash/RAM utilization.
type Status string

const (
	StatusOK       Status = "ok"
	StatusWarn     Status = "warn"
	StatusCritical Status = "critical"
	StatusUnknown  Status = "unknown"
)

// Config configures memory utilization warning and critical thresholds.
type Config struct {
	WarnPct     float64 `json:"warn_pct"`
	CriticalPct float64 `json:"critical_pct"`
}

// SectionSize mirrors an executable section entry from arduino-cli compile --json.
type SectionSize struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	MaxSize int64  `json:"max_size"`
}

// Usage describes Flash or RAM utilization and optional delta vs. previous build.
type Usage struct {
	UsedBytes  int64    `json:"used_bytes"`
	MaxBytes   int64    `json:"max_bytes"`
	FreeBytes  int64    `json:"free_bytes"`
	UsedPct    float64  `json:"used_pct"`
	Status     Status   `json:"status"`
	DeltaBytes *int64   `json:"delta_bytes,omitempty"`
	DeltaPct   *float64 `json:"delta_pct,omitempty"`
	Source     string   `json:"source"`
}

// Snapshot is the structured memory report persisted at <build_path>/.arduino-mcp-memory.json.
type Snapshot struct {
	SchemaVersion int           `json:"schema_version"`
	FQBN          string        `json:"fqbn"`
	BuildPath     string        `json:"build_path,omitempty"`
	MeasuredAtUTC time.Time     `json:"measured_at_utc"`
	Flash         Usage         `json:"flash"`
	RAM           Usage         `json:"ram"`
	OverallStatus Status        `json:"overall_status"`
	Sections      []SectionSize `json:"sections,omitempty"`
	WarnPct       float64       `json:"warn_pct"`
	CriticalPct   float64       `json:"critical_pct"`
	Warnings      []string      `json:"warnings,omitempty"`
}

// ComputeRequest specifies inputs for computing a Flash/RAM memory snapshot.
type ComputeRequest struct {
	FQBN        string
	BuildPath   string
	Sections    []SectionSize
	CompilerOut string
	Config      Config
}

// Reporter computes, persists, and reads Flash/RAM memory snapshots safely.
type Reporter struct {
	workspace  fsguard.WorkspaceResolver
	extraRoots []*fsguard.ReadOnlyRootGuard
	clock      domain.Clock
	config     Config
}

// NewReporter creates a Reporter bound to workspace and optional read-only extraRoots.
func NewReporter(workspace fsguard.WorkspaceResolver, extraRoots []*fsguard.ReadOnlyRootGuard, clock domain.Clock, cfg Config) (*Reporter, error) {
	normCfg, err := NormalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	if clock == nil {
		clock = domain.RealClock{}
	}
	rootsCopy := make([]*fsguard.ReadOnlyRootGuard, 0, len(extraRoots))
	for _, r := range extraRoots {
		if r != nil {
			rootsCopy = append(rootsCopy, r)
		}
	}
	return &Reporter{
		workspace:  workspace,
		extraRoots: rootsCopy,
		clock:      clock,
		config:     normCfg,
	}, nil
}

// NormalizeConfig applies default thresholds and validates 0 < WarnPct <= CriticalPct <= 100.
func NormalizeConfig(cfg Config) (Config, error) {
	if cfg.WarnPct == 0 {
		cfg.WarnPct = DefaultWarnPct
	}
	if cfg.CriticalPct == 0 {
		cfg.CriticalPct = DefaultCriticalPct
	}
	if math.IsNaN(cfg.WarnPct) || math.IsInf(cfg.WarnPct, 0) || cfg.WarnPct <= 0 || cfg.WarnPct > 100 {
		return Config{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid memory warn_pct %v", cfg.WarnPct),
			"warn_pct must be a finite number in (0, 100].",
		)
	}
	if math.IsNaN(cfg.CriticalPct) || math.IsInf(cfg.CriticalPct, 0) || cfg.CriticalPct <= 0 || cfg.CriticalPct > 100 {
		return Config{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid memory critical_pct %v", cfg.CriticalPct),
			"critical_pct must be a finite number in (0, 100].",
		)
	}
	if cfg.WarnPct > cfg.CriticalPct {
		return Config{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("memory warn_pct (%v) must not exceed critical_pct (%v)", cfg.WarnPct, cfg.CriticalPct),
			"Configure warn_pct <= critical_pct.",
		)
	}
	return cfg, nil
}

// Compute builds a memory snapshot purely in memory without touching disk.
func (r *Reporter) Compute(req ComputeRequest) (*Snapshot, error) {
	cfg := r.config
	if req.Config.WarnPct != 0 || req.Config.CriticalPct != 0 {
		var err error
		cfg, err = NormalizeConfig(req.Config)
		if err != nil {
			return nil, err
		}
	}

	flash, ram := aggregateSections(req.Sections)
	if req.CompilerOut != "" {
		tail := req.CompilerOut
		hasTail := len(req.CompilerOut) > compilerOutTailWindow
		if hasTail {
			tail = req.CompilerOut[len(req.CompilerOut)-compilerOutTailWindow:]
		}
		if flash.Source == "none" || flash.MaxBytes <= 0 {
			if used, max, ok := parseUsageRegexWithTail(flashOutRegex, tail, req.CompilerOut, hasTail); ok {
				flash.UsedBytes = used
				flash.MaxBytes = max
				flash.Source = "compiler_out"
			}
		}
		if ram.Source == "none" || ram.MaxBytes <= 0 {
			if used, max, ok := parseUsageRegexWithTail(ramOutRegex, tail, req.CompilerOut, hasTail); ok {
				ram.UsedBytes = used
				ram.MaxBytes = max
				ram.Source = "compiler_out"
			}
		}
	}
	finalizeUsage(&flash, cfg)
	finalizeUsage(&ram, cfg)

	sectionsCopy := make([]SectionSize, len(req.Sections))
	copy(sectionsCopy, req.Sections)
	if len(sectionsCopy) == 0 {
		sectionsCopy = nil
	}

	return &Snapshot{
		SchemaVersion: SnapshotSchemaVersion,
		FQBN:          req.FQBN,
		BuildPath:     req.BuildPath,
		MeasuredAtUTC: r.clock.Now().UTC(),
		Flash:         flash,
		RAM:           ram,
		OverallStatus: worstStatus(flash.Status, ram.Status),
		Sections:      sectionsCopy,
		WarnPct:       cfg.WarnPct,
		CriticalPct:   cfg.CriticalPct,
	}, nil
}

func aggregateSections(sections []SectionSize) (flash, ram Usage) {
	flash.Source = "none"
	ram.Source = "none"
	hasFlash := false
	hasRAM := false

	for _, s := range sections {
		if s.Size < 0 {
			continue
		}
		name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s.Name)), ".")
		switch {
		case isFlashSection(name):
			hasFlash = true
			flash.UsedBytes += s.Size
			if s.MaxSize > 0 && s.MaxSize > flash.MaxBytes {
				flash.MaxBytes = s.MaxSize
			}
		case isRAMSection(name):
			hasRAM = true
			ram.UsedBytes += s.Size
			if s.MaxSize > 0 && s.MaxSize > ram.MaxBytes {
				ram.MaxBytes = s.MaxSize
			}
		}
	}
	if hasFlash {
		flash.Source = "sections"
	}
	if hasRAM {
		ram.Source = "sections"
	}
	return flash, ram
}

func isFlashSection(lowerName string) bool {
	return lowerName == "text" ||
		lowerName == "flash" ||
		lowerName == "irom" ||
		lowerName == "rodata" ||
		strings.Contains(lowerName, "rodata") ||
		strings.Contains(lowerName, "flash") ||
		strings.Contains(lowerName, "program")
}

func isRAMSection(lowerName string) bool {
	if strings.Contains(lowerName, "rodata") {
		return false
	}
	return lowerName == "data" ||
		lowerName == "dram" ||
		lowerName == "ram" ||
		lowerName == "bss" ||
		lowerName == "iram_data" ||
		strings.HasPrefix(lowerName, "dram") ||
		strings.Contains(lowerName, "dynamic") ||
		strings.Contains(lowerName, "sram") ||
		strings.HasSuffix(lowerName, "_data")
}

func finalizeUsage(u *Usage, cfg Config) {
	if u.MaxBytes <= 0 {
		u.FreeBytes = 0
		u.UsedPct = 0
		u.Status = StatusUnknown
		return
	}
	u.FreeBytes = u.MaxBytes - u.UsedBytes
	u.UsedPct = math.Round((float64(u.UsedBytes)/float64(u.MaxBytes))*10000) / 100
	switch {
	case u.UsedPct >= cfg.CriticalPct:
		u.Status = StatusCritical
	case u.UsedPct >= cfg.WarnPct:
		u.Status = StatusWarn
	default:
		u.Status = StatusOK
	}
}

func statusRank(s Status) int {
	switch s {
	case StatusCritical:
		return 3
	case StatusWarn:
		return 2
	case StatusOK:
		return 1
	default:
		return 0
	}
}

func worstStatus(a, b Status) Status {
	if statusRank(a) >= statusRank(b) {
		return a
	}
	return b
}

func parseUsageRegexWithTail(re *regexp.Regexp, tail, full string, hasTail bool) (used, max int64, ok bool) {
	if hasTail {
		if u, mx, matched := parseUsageRegex(re, tail); matched {
			return u, mx, true
		}
	}
	return parseUsageRegex(re, full)
}

func parseUsageRegex(re *regexp.Regexp, compilerOut string) (used, max int64, ok bool) {
	m := re.FindStringSubmatch(compilerOut)
	if len(m) != 3 {
		return 0, 0, false
	}
	u, err := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
	if err != nil || u < 0 {
		return 0, 0, false
	}
	mx, err := strconv.ParseInt(strings.ReplaceAll(m[2], ",", ""), 10, 64)
	if err != nil || mx <= 0 {
		return 0, 0, false
	}
	return u, mx, true
}

// ComputeAndPersist computes the memory snapshot, loads any previous snapshot inside
// WorkspaceGuard to compute deltas (tolerating missing/corrupt/wrong-schema snapshots
// with a warning), and atomically writes .arduino-mcp-memory.json.
func (r *Reporter) ComputeAndPersist(req ComputeRequest) (*Snapshot, error) {
	if r.workspace == nil {
		return nil, domain.NewError(domain.ErrInternal, "workspace guard is not configured", "")
	}
	buildAbs, err := r.workspace.Resolve(req.BuildPath, fsguard.ResolveOpts{
		MustExist: true,
		MustBeDir: true,
	})
	if err != nil {
		return nil, err
	}
	req.BuildPath = buildAbs

	snap, err := r.Compute(req)
	if err != nil {
		return nil, err
	}

	snapPath := filepath.Join(buildAbs, SnapshotFilename)
	prev, found, readErr := readSnapshot(buildAbs)
	if readErr != nil {
		// Security/type failures (symlink escape, non-regular file) must fail loudly.
		if domain.IsCode(readErr, domain.ErrWorkspaceEscape) || domain.IsCode(readErr, domain.ErrValidation) {
			return nil, readErr
		}
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("previous memory snapshot ignored: %v", readErr))
	} else if found {
		applyDelta(&snap.Flash, prev.Flash)
		applyDelta(&snap.RAM, prev.RAM)
	}

	if err := writeSnapshotAtomic(buildAbs, snapPath, snap); err != nil {
		return nil, err
	}
	return snap, nil
}

// ReadCached reads a previously persisted .arduino-mcp-memory.json from WorkspaceGuard
// or an authorized ReadOnlyRootGuard extra root.
func (r *Reporter) ReadCached(buildPath string) (*Snapshot, error) {
	if r.workspace == nil {
		return nil, domain.NewError(domain.ErrInternal, "workspace guard is not configured", "")
	}
	buildAbs, err := r.resolveReadBuildDir(buildPath)
	if err != nil {
		return nil, err
	}

	snapPath := filepath.Join(buildAbs, SnapshotFilename)
	snap, found, err := readSnapshot(buildAbs)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("memory snapshot not found at %q", snapPath),
			"Compile the sketch first via sketch_compile or pass compile: true to memory_report.",
		)
	}
	return snap, nil
}

func (r *Reporter) resolveReadBuildDir(rawPath string) (string, error) {
	wsResolved, wsErr := r.workspace.Resolve(rawPath, fsguard.ResolveOpts{
		MustExist: true,
		MustBeDir: true,
	})
	if wsErr == nil {
		return wsResolved, nil
	}
	if !domain.IsCode(wsErr, domain.ErrWorkspaceEscape) {
		return "", wsErr
	}
	for _, extra := range r.extraRoots {
		resolved, err := extra.Resolve(rawPath, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
			AllowRoot: true,
		})
		if err == nil {
			return resolved, nil
		}
		if !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			return "", err
		}
	}
	return "", wsErr
}

func applyDelta(cur *Usage, prev Usage) {
	if cur.Source == "none" || prev.Source == "none" {
		return
	}
	delta := cur.UsedBytes - prev.UsedBytes
	cur.DeltaBytes = &delta
	if cur.MaxBytes > 0 && prev.MaxBytes > 0 {
		diff := cur.UsedPct - prev.UsedPct
		if !math.IsNaN(diff) && !math.IsInf(diff, 0) {
			dp := math.Round(diff*100) / 100
			if !math.IsNaN(dp) && !math.IsInf(dp, 0) {
				cur.DeltaPct = &dp
			}
		}
	}
}

func validateSnapshotPathEntry(snapPath string) (bool, error) {
	info, err := os.Lstat(snapPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to inspect memory snapshot path %q", snapPath),
			"Verify build directory permissions.",
			err,
		)
	}
	mode := info.Mode()
	if mode&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return true, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("memory snapshot path %q must not be a symlink or reparse point", snapPath),
			"Remove the symlink or junction at .arduino-mcp-memory.json and recompile.",
		)
	}
	if !mode.IsRegular() {
		return true, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("memory snapshot path %q is not a regular file", snapPath),
			"Remove the non-regular entry at .arduino-mcp-memory.json and recompile.",
		)
	}
	return true, nil
}

// ReadSnapshotFromRoot safely reads and validates a persisted memory snapshot JSON
// file from relPath inside root using non-following, root-confined open semantics.
// Returns os.ErrNotExist when the target file does not exist.
func ReadSnapshotFromRoot(root *os.Root, relPath string) (*Snapshot, error) {
	if root == nil {
		return nil, domain.NewError(
			domain.ErrValidation,
			"root handle must not be nil",
			"Open the directory with os.OpenRoot before calling ReadSnapshotFromRoot.",
		)
	}
	if relPath == "" || filepath.IsAbs(relPath) {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("memory snapshot relative path %q must be non-empty and relative", relPath),
			"Provide a relative path inside the opened root.",
		)
	}
	for i := 0; i < len(relPath); i++ {
		if relPath[i] < 0x20 || relPath[i] == 0x7f {
			return nil, domain.NewError(
				domain.ErrValidation,
				"memory snapshot relative path contains invalid control characters",
				"Provide a clean relative path.",
			)
		}
	}
	snap, found, err := readSnapshotFromRoot(root, relPath, relPath)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, os.ErrNotExist
	}
	return snap, nil
}

func readSnapshot(buildAbs string) (*Snapshot, bool, error) {
	snapPath := filepath.Join(buildAbs, SnapshotFilename)
	root, err := os.OpenRoot(buildAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to open build directory for memory snapshot %q", snapPath),
			"Verify build directory permissions.",
			err,
		)
	}
	defer root.Close()
	return readSnapshotFromRoot(root, SnapshotFilename, snapPath)
}

func readSnapshotFromRoot(root *os.Root, relPath, displayPath string) (*Snapshot, bool, error) {
	linfo, err := root.Lstat(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("failed to inspect memory snapshot path %q", displayPath),
			"Verify build directory permissions.",
			err,
		)
	}
	mode := linfo.Mode()
	if mode&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, false, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("memory snapshot path %q must not be a symlink or reparse point", displayPath),
			"Remove the symlink or junction at .arduino-mcp-memory.json and recompile.",
		)
	}
	if !mode.IsRegular() {
		return nil, false, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("memory snapshot path %q is not a regular file", displayPath),
			"Remove the non-regular entry at .arduino-mcp-memory.json and recompile.",
		)
	}

	f, err := fsguard.OpenRootRegularNoFollow(root, relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, domain.WrapError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("memory snapshot path %q failed safe root-confined open", displayPath),
			"Ensure .arduino-mcp-memory.json is a regular file and not a symlink or reparse point.",
			err,
		)
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, false, domain.WrapError(domain.ErrValidation, "failed to stat memory snapshot", "", err)
	}
	if !finfo.Mode().IsRegular() {
		return nil, false, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("memory snapshot path %q is not a regular file", displayPath),
			"Remove the non-regular entry at .arduino-mcp-memory.json and recompile.",
		)
	}
	if !os.SameFile(linfo, finfo) {
		return nil, false, domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("memory snapshot path %q changed while opening", displayPath),
			"Ensure no concurrent process replaces .arduino-mcp-memory.json during reads.",
		)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxSnapshotBytes+1))
	if err != nil {
		return nil, false, domain.WrapError(domain.ErrValidation, "failed to read memory snapshot", "", err)
	}
	if len(data) > maxSnapshotBytes {
		return nil, false, domain.NewError(
			domain.ErrParseJSON,
			fmt.Sprintf("memory snapshot exceeds maximum allowed size of %d bytes", maxSnapshotBytes),
			"Recompile via sketch_compile to regenerate .arduino-mcp-memory.json.",
		)
	}

	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, false, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse .arduino-mcp-memory.json",
			"Recompile via sketch_compile to regenerate a clean memory snapshot.",
			err,
		)
	}
	if snap.SchemaVersion != SnapshotSchemaVersion {
		return nil, false, domain.NewError(
			domain.ErrParseJSON,
			fmt.Sprintf("unsupported memory snapshot schema_version %d", snap.SchemaVersion),
			"Recompile via sketch_compile to regenerate .arduino-mcp-memory.json.",
		)
	}
	if !isValidPersistedPct(snap.Flash.UsedPct) || !isValidPersistedPct(snap.RAM.UsedPct) {
		return nil, false, domain.NewError(
			domain.ErrParseJSON,
			"memory snapshot contains non-finite or out-of-range used_pct",
			"Recompile via sketch_compile to regenerate .arduino-mcp-memory.json.",
		)
	}
	return &snap, true, nil
}

func isValidPersistedPct(pct float64) bool {
	return !math.IsNaN(pct) && !math.IsInf(pct, 0) && math.Abs(pct) <= maxPersistedUsedPct
}

func writeSnapshotAtomic(buildAbs, snapPath string, snap *Snapshot) error {
	expected := filepath.Join(filepath.Clean(buildAbs), SnapshotFilename)
	if filepath.Clean(snapPath) != expected {
		return domain.NewError(
			domain.ErrWorkspaceEscape,
			fmt.Sprintf("refusing to write memory snapshot outside expected build path %q", expected),
			"Ensure .arduino-mcp-memory.json is not redirected via symlink or reparse point.",
		)
	}

	payload, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return domain.WrapError(domain.ErrInternal, "failed to serialize memory snapshot", "", err)
	}
	payload = append(payload, '\n')
	if len(payload) > maxSnapshotBytes {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("serialized memory snapshot exceeds maximum allowed size of %d bytes", maxSnapshotBytes),
			"Reduce build section metadata size.",
		)
	}

	tmpFile, err := os.CreateTemp(buildAbs, ".arduino-mcp-memory-*.tmp")
	if err != nil {
		return domain.WrapError(domain.ErrInternal, "failed to create temporary memory snapshot file", "", err)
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
		return domain.WrapError(domain.ErrInternal, "failed to write temporary memory snapshot file", "", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return domain.WrapError(domain.ErrInternal, "failed to sync temporary memory snapshot file", "", err)
	}
	if err := tmpFile.Close(); err != nil {
		return domain.WrapError(domain.ErrInternal, "failed to close temporary memory snapshot file", "", err)
	}

	if _, err := validateSnapshotPathEntry(snapPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, snapPath); err != nil {
		return domain.WrapError(domain.ErrInternal, "failed to atomically persist memory snapshot", "", err)
	}
	cleanupTmp = false
	return nil
}
