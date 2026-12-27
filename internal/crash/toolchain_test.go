package crash

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	g, err := fsguard.NewReadOnlyRootGuard(dir)
	if err != nil {
		t.Fatalf("NewReadOnlyRootGuard(%q): %v", dir, err)
	}
	return g.Root()
}

func createFakeToolchainBin(t *testing.T, path string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte("fake"), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func TestCompareToolchainVersions_OrderingAndTransitivity(t *testing.T) {
	ordered := []string{
		"1.0.0-dev",
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-beta",
		"1.0.0-rc1",
		"1.0.0-rc2",
		"1.0.0",
		"1.0.0-patch1",
		"1.0.1",
		"8.4.0+2021r2-patch3",
		"8.4.0+2021r2-patch5",
		"12.2.0_20230208",
		"13.2.0_20240530",
		"14.2.0_20241119",
		"99999999999999999999999999999",
		"100000000000000000000000000000",
	}

	for i := 0; i < len(ordered); i++ {
		if got := CompareToolchainVersions(ordered[i], ordered[i]); got != 0 {
			t.Fatalf("Compare(%q, %q) = %d, want 0", ordered[i], ordered[i], got)
		}
		for j := i + 1; j < len(ordered); j++ {
			ab := CompareToolchainVersions(ordered[i], ordered[j])
			ba := CompareToolchainVersions(ordered[j], ordered[i])
			if ab >= 0 {
				t.Errorf("Compare(%q, %q) = %d, want < 0", ordered[i], ordered[j], ab)
			}
			if ba <= 0 {
				t.Errorf("Compare(%q, %q) = %d, want > 0", ordered[j], ordered[i], ba)
			}
		}
	}

	// Exhaustive transitivity check on a mixed set including edge tokens.
	pool := []string{
		"1.0.0-dev", "1.0.0-alpha", "1.0.0-beta", "1.0.0-rc", "1.0.0",
		"1.0.0-esp", "1.0.0-gcc", "1.0.0-patch1", "1.0.0-r2", "1.0.0.1",
		"1.0.0+01", "1.0.0+1", "1.2", "1.2.0", "12.2.0_20230208", "8.4.0+2021r2-patch5",
	}
	for _, a := range pool {
		for _, b := range pool {
			ab := CompareToolchainVersions(a, b)
			ba := CompareToolchainVersions(b, a)
			if ab == 0 && ba != 0 || ab < 0 && ba <= 0 || ab > 0 && ba >= 0 {
				t.Fatalf("antisymmetry violated for (%q, %q): ab=%d ba=%d", a, b, ab, ba)
			}
			for _, c := range pool {
				bc := CompareToolchainVersions(b, c)
				ac := CompareToolchainVersions(a, c)
				if ab < 0 && bc < 0 && ac >= 0 {
					t.Fatalf("transitivity violated: %q < %q < %q, but ac=%d", a, b, c, ac)
				}
				if ab == 0 && bc == 0 && ac != 0 {
					t.Fatalf("equivalence transitivity violated: %q == %q == %q, but ac=%d", a, b, c, ac)
				}
			}
		}
	}
}

func TestPackageToolchainResolver_PrecedenceAndVersions(t *testing.T) {
	dataDir := canonicalTempDir(t)
	pkgRoot := filepath.Join(dataDir, "packages")
	ext := exeSuffix()

	// Create Core 2.x and Core 3.x Xtensa side-by-side with multiple versions.
	createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "xtensa-esp32-elf-gcc", "gcc8_4_0-esp-2021r2-patch5", "bin", "xtensa-esp32-elf-addr2line"+ext), 0o755)
	oldX32 := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "esp-x32", "2302", "bin", "xtensa-esp-elf-addr2line"+ext), 0o755)
	newX32 := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "esp-x32", "2411", "bin", "xtensa-esp-elf-addr2line"+ext), 0o755)
	_ = oldX32

	// Create Core 2.x and Core 3.x RISC-V side-by-side.
	createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "riscv32-esp-elf-gcc", "8.4.0+2021r2-patch5", "bin", "riscv32-esp-elf-addr2line"+ext), 0o755)
	newRV32 := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "esp-rv32", "2411", "bin", "riscv32-esp-elf-addr2line"+ext), 0o755)

	// Create ESP8266.
	createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp8266", "tools", "xtensa-lx106-elf-gcc", "3.1.0-gcc10.3-e5f9fec", "bin", "xtensa-lx106-elf-addr2line"+ext), 0o755)
	new8266 := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp8266", "tools", "xtensa-lx106-elf-gcc", "3.2.0-gcc12.2-abcdef0", "bin", "xtensa-lx106-elf-addr2line"+ext), 0o755)

	// Create a manifest-referenced compiler dir inside packages/ to verify Priority 1.
	manifestBin := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "esp-x32", "2302-custom", "bin", "xtensa-esp-elf-addr2line"+ext), 0o755)

	resolver := NewPackageToolchainResolver(DataDirProviderFunc(func(ctx context.Context) (string, error) {
		return dataDir, nil
	}))

	// Priority 1: manifest_compiler_path inside packages/.
	res, err := resolver.Resolve(context.Background(), ToolchainRequest{
		Arch:         domain.ArchESP32Xtensa,
		ChipHint:     "esp32",
		CompilerPath: filepath.Dir(manifestBin),
	})
	if err != nil {
		t.Fatalf("Resolve(manifest) error = %v", err)
	}
	if res.Source != "manifest_compiler_path" || res.Addr2LinePath != manifestBin {
		t.Fatalf("manifest resolution = (%q, %q), want (manifest_compiler_path, %q)", res.Source, res.Addr2LinePath, manifestBin)
	}

	// Priority 1 escaped outside packages/ MUST be skipped to Priority 2.
	outsideDir := t.TempDir()
	createFakeToolchainBin(t, filepath.Join(outsideDir, "xtensa-esp-elf-addr2line"+ext), 0o755)
	res, err = resolver.Resolve(context.Background(), ToolchainRequest{
		Arch:         domain.ArchESP32Xtensa,
		ChipHint:     "esp32",
		CompilerPath: outsideDir,
	})
	if err != nil {
		t.Fatalf("Resolve(escaped manifest) error = %v", err)
	}
	if res.Source != "esp32_core3_x32" || res.Addr2LinePath != newX32 || res.Version != "2411" {
		t.Fatalf("escaped fallback = %+v, want esp32_core3_x32 %q v2411", res, newX32)
	}

	// RISC-V Core 3.x wins over Core 2.x.
	res, err = resolver.Resolve(context.Background(), ToolchainRequest{
		Arch:     domain.ArchESP32RISCV,
		ChipHint: "esp32c3",
	})
	if err != nil {
		t.Fatalf("Resolve(riscv) error = %v", err)
	}
	if res.Source != "esp32_core3_rv32" || res.Addr2LinePath != newRV32 {
		t.Fatalf("riscv resolution = %+v, want esp32_core3_rv32 %q", res, newRV32)
	}

	// ESP8266 selects highest natural version.
	res, err = resolver.Resolve(context.Background(), ToolchainRequest{
		Arch: domain.ArchESP8266Xtensa,
	})
	if err != nil {
		t.Fatalf("Resolve(esp8266) error = %v", err)
	}
	if res.Source != "esp8266_lx106" || res.Addr2LinePath != new8266 {
		t.Fatalf("esp8266 resolution = %+v, want esp8266_lx106 %q", res, new8266)
	}
}

func TestPackageToolchainResolver_Core2FallbacksAndChipSpecific(t *testing.T) {
	dataDir := canonicalTempDir(t)
	pkgRoot := filepath.Join(dataDir, "packages")
	ext := exeSuffix()

	s3Bin := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "xtensa-esp32s3-elf-gcc", "8.4.0+2021r2-patch3", "bin", "xtensa-esp32s3-elf-addr2line"+ext), 0o755)
	s3New := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "xtensa-esp32s3-elf-gcc", "8.4.0+2021r2-patch5", "bin", "xtensa-esp32s3-elf-addr2line"+ext), 0o755)
	rv2Bin := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "riscv32-esp-elf-gcc", "12.2.0_20230208", "bin", "riscv32-esp-elf-addr2line"+ext), 0o755)
	_ = s3Bin

	resolver := NewPackageToolchainResolver(DataDirProviderFunc(func(ctx context.Context) (string, error) {
		return dataDir, nil
	}))

	res, err := resolver.Resolve(context.Background(), ToolchainRequest{Arch: domain.ArchESP32Xtensa, ChipHint: "esp32s3"})
	if err != nil {
		t.Fatalf("Resolve(core2 xtensa) error = %v", err)
	}
	if res.Source != "esp32_core2_xtensa" || res.Addr2LinePath != s3New {
		t.Fatalf("core2 xtensa = %+v, want %q", res, s3New)
	}

	res, err = resolver.Resolve(context.Background(), ToolchainRequest{Arch: domain.ArchESP32RISCV, ChipHint: "esp32c6"})
	if err != nil {
		t.Fatalf("Resolve(core2 riscv) error = %v", err)
	}
	if res.Source != "esp32_core2_riscv" || res.Addr2LinePath != rv2Bin {
		t.Fatalf("core2 riscv = %+v, want %q", res, rv2Bin)
	}

	// Non-executable file ignored on Unix.
	if runtime.GOOS != "windows" {
		unixDataDir := canonicalTempDir(t)
		nonExec := createFakeToolchainBin(t, filepath.Join(unixDataDir, "packages", "esp32", "tools", "esp-rv32", "9999", "bin", "riscv32-esp-elf-addr2line"), 0o644)
		_ = nonExec
		unixRes := NewPackageToolchainResolver(DataDirProviderFunc(func(ctx context.Context) (string, error) {
			return unixDataDir, nil
		}))
		_, err := unixRes.Resolve(context.Background(), ToolchainRequest{Arch: domain.ArchESP32RISCV})
		if !domain.IsCode(err, domain.ErrToolchainNotFound) {
			t.Fatalf("non-exec err = %v, want ErrToolchainNotFound", err)
		}
	}
}

func TestPackageToolchainResolver_ErrorsAndCancellation(t *testing.T) {
	// Missing packages dir -> ErrToolchainNotFound (NOT ErrValidation), with actionable hint & details.
	emptyDataDir := canonicalTempDir(t)
	resolver := NewPackageToolchainResolver(DataDirProviderFunc(func(ctx context.Context) (string, error) {
		return emptyDataDir, nil
	}))
	_, err := resolver.Resolve(context.Background(), ToolchainRequest{Arch: domain.ArchESP32Xtensa})
	docErr, ok := domain.AsDoctorError(err)
	if !ok || docErr.Code != domain.ErrToolchainNotFound {
		t.Fatalf("missing packages err = %v, want ErrToolchainNotFound", err)
	}
	if !strings.Contains(docErr.Hint, "arduino-cli core install") {
		t.Fatalf("expected core install hint, got %q", docErr.Hint)
	}
	if docErr.Details["packages_root"] == "" {
		t.Fatalf("expected packages_root in Details, got %v", docErr.Details)
	}

	// Canceled ctx must NOT fall back to OS default.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	providerCalled := false
	resolver2 := NewPackageToolchainResolver(DataDirProviderFunc(func(ctx context.Context) (string, error) {
		providerCalled = true
		return emptyDataDir, nil
	}))
	_, err = resolver2.Resolve(canceledCtx, ToolchainRequest{Arch: domain.ArchESP32Xtensa})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err = %v, want context.Canceled", err)
	}
	if providerCalled {
		t.Fatalf("provider should not be called when ctx is already canceled")
	}

	// Provider returning context.Canceled must propagate instead of OS fallback.
	resolver3 := NewPackageToolchainResolver(DataDirProviderFunc(func(ctx context.Context) (string, error) {
		return "", context.Canceled
	}))
	_, err = resolver3.Resolve(context.Background(), ToolchainRequest{Arch: domain.ArchESP32Xtensa})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("provider cancel err = %v, want context.Canceled", err)
	}
}

type mutableTestClock struct {
	now time.Time
}

func (c *mutableTestClock) Now() time.Time                         { return c.now }
func (c *mutableTestClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func TestNewCachedDataDirProvider_CachesSuccessSkipsErrorsAndExpires(t *testing.T) {
	clk := &mutableTestClock{now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	calls := 0
	var retDir string
	var retErr error
	inner := DataDirProviderFunc(func(context.Context) (string, error) {
		calls++
		return retDir, retErr
	})
	cached := NewCachedDataDirProvider(inner, 60*time.Second, clk)

	// Errors are NOT cached.
	retErr = errors.New("cli failed")
	if _, err := cached.ArduinoDataDir(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if _, err := cached.ArduinoDataDir(context.Background()); err == nil {
		t.Fatal("expected error on retry")
	}
	if calls != 2 {
		t.Fatalf("calls after 2 errors = %d, want 2", calls)
	}

	// Empty strings are NOT cached.
	retErr = nil
	retDir = "   "
	if got, err := cached.ArduinoDataDir(context.Background()); err != nil || got != "" {
		t.Fatalf("got (%q, %v), want empty", got, err)
	}
	if calls != 3 {
		t.Fatalf("calls after empty = %d, want 3", calls)
	}

	// Valid non-empty dir IS cached within TTL.
	retDir = "/tmp/Arduino15"
	if got, err := cached.ArduinoDataDir(context.Background()); err != nil || got != "/tmp/Arduino15" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	clk.now = clk.now.Add(30 * time.Second)
	if got, err := cached.ArduinoDataDir(context.Background()); err != nil || got != "/tmp/Arduino15" {
		t.Fatalf("got cached (%q, %v)", got, err)
	}
	if calls != 4 {
		t.Fatalf("calls within TTL = %d, want 4", calls)
	}

	// Expired TTL refreshes.
	clk.now = clk.now.Add(31 * time.Second)
	retDir = "/tmp/Arduino15-new"
	if got, err := cached.ArduinoDataDir(context.Background()); err != nil || got != "/tmp/Arduino15-new" {
		t.Fatalf("got refreshed (%q, %v)", got, err)
	}
	if calls != 5 {
		t.Fatalf("calls after expiry = %d, want 5", calls)
	}
}

func TestPackageToolchainResolver_ProbeArches(t *testing.T) {
	dataDir := canonicalTempDir(t)
	pkgRoot := filepath.Join(dataDir, "packages")
	ext := exeSuffix()

	xtensaBin := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "esp-x32", "2411", "bin", "xtensa-esp-elf-addr2line"+ext), 0o755)
	riscvBin := createFakeToolchainBin(t, filepath.Join(pkgRoot, "esp32", "tools", "esp-rv32", "2411", "bin", "riscv32-esp-elf-addr2line"+ext), 0o755)

	providerCalls := 0
	resolver := NewPackageToolchainResolver(DataDirProviderFunc(func(context.Context) (string, error) {
		providerCalls++
		return dataDir, nil
	}))

	arches := []domain.Arch{
		domain.ArchESP32Xtensa,
		domain.ArchESP32RISCV,
		domain.ArchESP8266Xtensa,
	}

	// Explicit dataDir avoids invoking provider.
	results := resolver.ProbeArches(context.Background(), dataDir, arches)
	if providerCalls != 0 {
		t.Fatalf("providerCalls = %d, want 0 when dataDir provided", providerCalls)
	}
	if len(results) != 3 {
		t.Fatalf("len(results) = %d, want 3", len(results))
	}
	if results[0].Arch != domain.ArchESP32Xtensa || results[0].Err != nil || results[0].Resolution == nil || results[0].Resolution.Addr2LinePath != xtensaBin {
		t.Fatalf("results[0] = %+v, want found %q", results[0], xtensaBin)
	}
	if results[1].Arch != domain.ArchESP32RISCV || results[1].Err != nil || results[1].Resolution == nil || results[1].Resolution.Addr2LinePath != riscvBin {
		t.Fatalf("results[1] = %+v, want found %q", results[1], riscvBin)
	}
	if results[2].Arch != domain.ArchESP8266Xtensa || !domain.IsCode(results[2].Err, domain.ErrToolchainNotFound) || results[2].Resolution != nil {
		t.Fatalf("results[2] = %+v, want ErrToolchainNotFound", results[2])
	}

	// Empty dataDir resolves via provider once for all arches.
	results = resolver.ProbeArches(context.Background(), "", arches)
	if providerCalls != 1 {
		t.Fatalf("providerCalls = %d, want 1 when dataDir empty", providerCalls)
	}
	if results[0].Err != nil || results[1].Err != nil || !domain.IsCode(results[2].Err, domain.ErrToolchainNotFound) {
		t.Fatalf("unexpected fallback results: %+v", results)
	}

	// Missing packages dir cleanly returns ErrToolchainNotFound for every requested arch.
	emptyDir := canonicalTempDir(t)
	missingResults := resolver.ProbeArches(context.Background(), emptyDir, arches)
	if len(missingResults) != 3 {
		t.Fatalf("len(missingResults) = %d, want 3", len(missingResults))
	}
	for i, res := range missingResults {
		if res.Arch != arches[i] || res.Resolution != nil || !domain.IsCode(res.Err, domain.ErrToolchainNotFound) {
			t.Errorf("missingResults[%d] = %+v, want ErrToolchainNotFound for %q", i, res, arches[i])
		}
	}

	// Canceled ctx returns context.Canceled for every requested arch without invoking provider.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	providerCalls = 0
	canceledResults := resolver.ProbeArches(canceledCtx, "", arches)
	if providerCalls != 0 {
		t.Fatalf("providerCalls on canceled ctx = %d, want 0", providerCalls)
	}
	for i, res := range canceledResults {
		if res.Arch != arches[i] || res.Resolution != nil || !errors.Is(res.Err, context.Canceled) {
			t.Errorf("canceledResults[%d] = %+v, want context.Canceled", i, res)
		}
	}

	// Empty arches slice returns empty slice.
	if got := resolver.ProbeArches(context.Background(), dataDir, nil); len(got) != 0 {
		t.Fatalf("ProbeArches(nil) = %+v, want empty", got)
	}
}
