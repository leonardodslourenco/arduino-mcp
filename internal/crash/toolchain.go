package crash

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

// NewCachedDataDirProvider wraps inner with a mutex-protected TTL cache.
// Errors and empty/whitespace-only directory values are never cached.
func NewCachedDataDirProvider(inner DataDirProvider, ttl time.Duration, clock domain.Clock) DataDirProvider {
	if inner == nil {
		return nil
	}
	if ttl <= 0 {
		return inner
	}
	if clock == nil {
		clock = domain.RealClock{}
	}
	return &cachedDataDirProvider{
		inner: inner,
		ttl:   ttl,
		clock: clock,
	}
}

type cachedDataDirProvider struct {
	inner DataDirProvider
	ttl   time.Duration
	clock domain.Clock

	mu        sync.Mutex
	cachedDir string
	expiresAt time.Time
}

func (p *cachedDataDirProvider) ArduinoDataDir(ctx context.Context) (string, error) {
	now := p.clock.Now()
	p.mu.Lock()
	if p.cachedDir != "" && now.Before(p.expiresAt) {
		dir := p.cachedDir
		p.mu.Unlock()
		return dir, nil
	}
	p.mu.Unlock()

	dir, err := p.inner.ArduinoDataDir(ctx)
	if err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return "", nil
	}

	p.mu.Lock()
	p.cachedDir = trimmed
	p.expiresAt = p.clock.Now().Add(p.ttl)
	p.mu.Unlock()
	return trimmed, nil
}

// PackageToolchainResolver discovers addr2line executables strictly inside
// <ArduinoDataDir>/packages following ADR-003 precedence rules.
type PackageToolchainResolver struct {
	provider DataDirProvider
}

// NewPackageToolchainResolver creates a PackageToolchainResolver backed by provider.
func NewPackageToolchainResolver(provider DataDirProvider) *PackageToolchainResolver {
	return &PackageToolchainResolver{provider: provider}
}

// ArchProbeResult holds the outcome of probing one target architecture.
type ArchProbeResult struct {
	Arch       domain.Arch
	Resolution *ToolchainResolution
	Err        error
}

// Resolve locates and validates an addr2line binary for req.
func (r *PackageToolchainResolver) Resolve(ctx context.Context, req ToolchainRequest) (*ToolchainResolution, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, domain.WrapError(domain.ErrInternal, "toolchain resolution canceled", "", err)
	}

	dataDir, err := r.resolveDataDir(ctx)
	if err != nil {
		return nil, err
	}

	packagesRoot := filepath.Join(dataDir, "packages")
	guard, err := fsguard.NewReadOnlyRootGuard(packagesRoot)
	if err != nil {
		return nil, missingPackagesError(dataDir, packagesRoot, req.Arch, err)
	}

	return resolveWithGuard(guard, dataDir, req)
}

// ProbeArches probes multiple target architectures while constructing the
// read-only packages directory guard only once. If dataDir is empty, it is
// resolved via the configured DataDirProvider once for the entire batch.
func (r *PackageToolchainResolver) ProbeArches(ctx context.Context, dataDir string, arches []domain.Arch) []ArchProbeResult {
	results := make([]ArchProbeResult, len(arches))
	if len(arches) == 0 {
		return results
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		wrapped := domain.WrapError(domain.ErrInternal, "toolchain resolution canceled", "", err)
		for i, arch := range arches {
			results[i] = ArchProbeResult{Arch: arch, Err: wrapped}
		}
		return results
	}

	resolvedDir := strings.TrimSpace(dataDir)
	if resolvedDir == "" {
		var err error
		resolvedDir, err = r.resolveDataDir(ctx)
		if err != nil {
			for i, arch := range arches {
				results[i] = ArchProbeResult{Arch: arch, Err: err}
			}
			return results
		}
	}

	packagesRoot := filepath.Join(resolvedDir, "packages")
	guard, err := fsguard.NewReadOnlyRootGuard(packagesRoot)
	if err != nil {
		for i, arch := range arches {
			results[i] = ArchProbeResult{
				Arch: arch,
				Err:  missingPackagesError(resolvedDir, packagesRoot, arch, err),
			}
		}
		return results
	}

	for i, arch := range arches {
		tc, resolveErr := resolveWithGuard(guard, resolvedDir, ToolchainRequest{Arch: arch})
		results[i] = ArchProbeResult{
			Arch:       arch,
			Resolution: tc,
			Err:        resolveErr,
		}
	}
	return results
}

func missingPackagesError(dataDir, packagesRoot string, arch domain.Arch, err error) error {
	return domain.WrapError(
		domain.ErrToolchainNotFound,
		fmt.Sprintf("Arduino packages directory is unavailable at %q", packagesRoot),
		"Install the target board core using `arduino-cli core install esp32:esp32` or `esp8266:esp8266`.",
		err,
	).WithDetails(map[string]any{
		"data_dir":      dataDir,
		"packages_root": packagesRoot,
		"arch":          arch,
	})
}

func resolveWithGuard(guard *fsguard.ReadOnlyRootGuard, dataDir string, req ToolchainRequest) (*ToolchainResolution, error) {
	suffix := exeSuffix()
	chip := normalizeChipHint(req.ChipHint)

	// Priority 1: sibling addr2line inside manifest compiler_path (strictly confined under packages/).
	if strings.TrimSpace(req.CompilerPath) != "" {
		if compilerDir, dirErr := guard.Resolve(req.CompilerPath, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
		}); dirErr == nil {
			for _, base := range manifestCandidateBinaries(req.Arch, chip) {
				binPath := filepath.Join(compilerDir, base+suffix)
				if resolved, ok := validateToolchainBinary(guard, binPath); ok {
					return &ToolchainResolution{
						Addr2LinePath: resolved,
						DataDir:       dataDir,
						PackagesRoot:  guard.Root(),
						Source:        "manifest_compiler_path",
						Version:       inferVersionFromToolchainDir(guard, compilerDir),
					}, nil
				}
			}
		}
		// Safely skip to Priority 2+ if manifest compiler_path is outside packages/ or missing.
	}

	switch req.Arch {
	case domain.ArchESP32Xtensa:
		// Priority 2a: Core 3.x esp-x32.
		if res, ok := probeVersionedTool(
			guard,
			dataDir,
			filepath.Join("esp32", "tools", "esp-x32"),
			xtensaCore3Binaries(chip),
			suffix,
			"esp32_core3_x32",
		); ok {
			return res, nil
		}
		// Priority 2b: Core 2.x xtensa-<chip>-elf-gcc.
		for _, c := range xtensaChipOrder(chip) {
			if res, ok := probeVersionedTool(
				guard,
				dataDir,
				filepath.Join("esp32", "tools", "xtensa-"+c+"-elf-gcc"),
				[]string{"xtensa-" + c + "-elf-addr2line"},
				suffix,
				"esp32_core2_xtensa",
			); ok {
				return res, nil
			}
		}

	case domain.ArchESP32RISCV:
		// Priority 3a: Core 3.x esp-rv32.
		if res, ok := probeVersionedTool(
			guard,
			dataDir,
			filepath.Join("esp32", "tools", "esp-rv32"),
			[]string{"riscv32-esp-elf-addr2line"},
			suffix,
			"esp32_core3_rv32",
		); ok {
			return res, nil
		}
		// Priority 3b: Core 2.x riscv32-esp-elf-gcc.
		if res, ok := probeVersionedTool(
			guard,
			dataDir,
			filepath.Join("esp32", "tools", "riscv32-esp-elf-gcc"),
			[]string{"riscv32-esp-elf-addr2line"},
			suffix,
			"esp32_core2_riscv",
		); ok {
			return res, nil
		}

	case domain.ArchESP8266Xtensa:
		// Priority 4: ESP8266 xtensa-lx106-elf-gcc.
		if res, ok := probeVersionedTool(
			guard,
			dataDir,
			filepath.Join("esp8266", "tools", "xtensa-lx106-elf-gcc"),
			[]string{"xtensa-lx106-elf-addr2line"},
			suffix,
			"esp8266_lx106",
		); ok {
			return res, nil
		}
	}

	hint := "Install the matching board core via `arduino-cli core install esp32:esp32` or `arduino-cli core install esp8266:esp8266`."
	if req.Arch == domain.ArchESP8266Xtensa {
		hint = "Install the ESP8266 core via `arduino-cli core install esp8266:esp8266`."
	} else if req.Arch == domain.ArchESP32Xtensa || req.Arch == domain.ArchESP32RISCV {
		hint = "Install the ESP32 core via `arduino-cli core install esp32:esp32`."
	}
	return nil, domain.NewError(
		domain.ErrToolchainNotFound,
		fmt.Sprintf("no compatible addr2line binary found for arch %q under %q", req.Arch, guard.Root()),
		hint,
	).WithDetails(map[string]any{
		"data_dir":      dataDir,
		"packages_root": guard.Root(),
		"arch":          req.Arch,
		"chip_hint":     chip,
	})
}

func (r *PackageToolchainResolver) resolveDataDir(ctx context.Context) (string, error) {
	if r != nil && r.provider != nil {
		dir, err := r.provider.ArduinoDataDir(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				return "", domain.WrapError(domain.ErrInternal, "data directory lookup canceled", "", err)
			}
			// Non-cancel provider error falls back to OS default.
		} else if strings.TrimSpace(dir) != "" {
			return strings.TrimSpace(dir), nil
		}
	}
	if err := ctx.Err(); err != nil {
		return "", domain.WrapError(domain.ErrInternal, "toolchain resolution canceled", "", err)
	}
	dir, err := defaultArduinoDataDir()
	if err != nil {
		return "", domain.WrapError(
			domain.ErrToolchainNotFound,
			"unable to determine default Arduino data directory",
			"Configure Arduino15 data directory via `arduino-cli config init`.",
			err,
		)
	}
	return dir, nil
}

func probeVersionedTool(
	guard *fsguard.ReadOnlyRootGuard,
	dataDir string,
	toolRelDir string,
	binNames []string,
	suffix string,
	source string,
) (*ToolchainResolution, bool) {
	toolAbs, err := guard.Resolve(toolRelDir, fsguard.ResolveOpts{
		MustExist: true,
		MustBeDir: true,
	})
	if err != nil {
		return nil, false
	}

	entries, err := os.ReadDir(toolAbs)
	if err != nil {
		return nil, false
	}

	type tokenizedVersion struct {
		name   string
		tokens []versionToken
	}
	var versions []tokenizedVersion
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			name := entry.Name()
			versions = append(versions, tokenizedVersion{
				name:   name,
				tokens: tokenizeVersion(name),
			})
		}
	}
	sort.Slice(versions, func(i, j int) bool {
		return compareTokenizedVersions(versions[i].name, versions[i].tokens, versions[j].name, versions[j].tokens) > 0
	})

	for _, ver := range versions {
		for _, base := range binNames {
			relBin := filepath.Join(toolRelDir, ver.name, "bin", base+suffix)
			if resolved, ok := validateToolchainBinary(guard, relBin); ok {
				return &ToolchainResolution{
					Addr2LinePath: resolved,
					DataDir:       dataDir,
					PackagesRoot:  guard.Root(),
					Source:        source,
					Version:       ver.name,
				}, true
			}
		}
	}
	return nil, false
}

func validateToolchainBinary(guard *fsguard.ReadOnlyRootGuard, path string) (string, bool) {
	resolved, err := guard.Resolve(path, fsguard.ResolveOpts{
		MustExist:  true,
		MustBeFile: true,
	})
	if err != nil {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !isExecutableFile(info) {
		return "", false
	}
	return resolved, true
}

func xtensaChipOrder(chip string) []string {
	switch chip {
	case "esp32s3":
		return []string{"esp32s3", "esp32", "esp32s2"}
	case "esp32s2":
		return []string{"esp32s2", "esp32", "esp32s3"}
	default:
		return []string{"esp32", "esp32s3", "esp32s2"}
	}
}

func xtensaCore3Binaries(chip string) []string {
	out := []string{"xtensa-esp-elf-addr2line"}
	for _, c := range xtensaChipOrder(chip) {
		out = append(out, "xtensa-"+c+"-elf-addr2line")
	}
	return out
}

func manifestCandidateBinaries(arch domain.Arch, chip string) []string {
	switch arch {
	case domain.ArchESP32Xtensa:
		return xtensaCore3Binaries(chip)
	case domain.ArchESP32RISCV:
		return []string{"riscv32-esp-elf-addr2line"}
	case domain.ArchESP8266Xtensa:
		return []string{"xtensa-lx106-elf-addr2line"}
	default:
		return []string{
			"xtensa-esp-elf-addr2line",
			"xtensa-esp32-elf-addr2line",
			"xtensa-esp32s3-elf-addr2line",
			"xtensa-esp32s2-elf-addr2line",
			"riscv32-esp-elf-addr2line",
			"xtensa-lx106-elf-addr2line",
		}
	}
}

func inferVersionFromToolchainDir(guard *fsguard.ReadOnlyRootGuard, compilerDir string) string {
	rel, err := guard.Rel(compilerDir)
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	// Expected layout: <pkg>/tools/<tool>/<ver>/bin
	if len(parts) == 5 && parts[1] == "tools" && parts[4] == "bin" {
		return parts[3]
	}
	return ""
}

// versionToken represents one comparable element in a 4-tier strict weak ordering:
//   - rank 0: pre-release tag (dev < alpha < beta < rc)
//   - rank 1: end-of-tokens sentinel
//   - rank 2: arbitrary-length numeric run (leading zeros stripped)
//   - rank 3: non-prerelease ASCII letter run
type versionToken struct {
	rank   int
	preOrd int
	text   string
}

var eofVersionToken = versionToken{rank: 1}

// CompareToolchainVersions compares two toolchain version strings using a strict
// weak ordering suitable for sort.Slice, supporting arbitrary-length decimal runs
// and Espressif version tags.
func CompareToolchainVersions(a, b string) int {
	return compareTokenizedVersions(a, tokenizeVersion(a), b, tokenizeVersion(b))
}

func compareTokenizedVersions(a string, ta []versionToken, b string, tb []versionToken) int {

	limit := len(ta)
	if len(tb) > limit {
		limit = len(tb)
	}

	for i := 0; i < limit; i++ {
		va := eofVersionToken
		if i < len(ta) {
			va = ta[i]
		}
		vb := eofVersionToken
		if i < len(tb) {
			vb = tb[i]
		}
		if cmp := compareVersionToken(va, vb); cmp != 0 {
			return cmp
		}
	}
	return strings.Compare(a, b)
}

func tokenizeVersion(s string) []versionToken {
	var tokens []versionToken
	for i := 0; i < len(s); {
		c := s[i]
		if c == '.' || c == '-' || c == '_' || c == '+' {
			i++
			continue
		}
		if c >= '0' && c <= '9' {
			start := i
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			digits := strings.TrimLeft(s[start:i], "0")
			if digits == "" {
				digits = "0"
			}
			tokens = append(tokens, versionToken{rank: 2, text: digits})
			continue
		}
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			start := i
			for i < len(s) && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z')) {
				i++
			}
			word := strings.ToLower(s[start:i])
			if preOrd, ok := prereleaseRank(word); ok {
				tokens = append(tokens, versionToken{rank: 0, preOrd: preOrd, text: word})
			} else {
				tokens = append(tokens, versionToken{rank: 3, text: word})
			}
			continue
		}
		// Any other separator/symbol is skipped deterministically.
		i++
	}
	return tokens
}

func prereleaseRank(word string) (int, bool) {
	switch word {
	case "dev":
		return 0, true
	case "alpha":
		return 1, true
	case "beta":
		return 2, true
	case "rc":
		return 3, true
	default:
		return 0, false
	}
}

func compareVersionToken(a, b versionToken) int {
	if a.rank != b.rank {
		if a.rank < b.rank {
			return -1
		}
		return 1
	}
	switch a.rank {
	case 0:
		if a.preOrd != b.preOrd {
			if a.preOrd < b.preOrd {
				return -1
			}
			return 1
		}
		return 0
	case 1:
		return 0
	case 2:
		if len(a.text) != len(b.text) {
			if len(a.text) < len(b.text) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.text, b.text)
	default:
		return strings.Compare(a.text, b.text)
	}
}
