package memreport

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

func TestCompute_StructuredSections(t *testing.T) {
	tests := []struct {
		name            string
		sections        []SectionSize
		cfg             Config
		wantFlashUsed   int64
		wantFlashMax    int64
		wantFlashFree   int64
		wantFlashPct    float64
		wantFlashStatus Status
		wantRAMUsed     int64
		wantRAMMax      int64
		wantRAMFree     int64
		wantRAMPct      float64
		wantRAMStatus   Status
		wantOverall     Status
	}{
		{
			name: "esp32 text and data sections ok",
			sections: []SectionSize{
				{Name: "text", Size: 274821, MaxSize: 1310720},
				{Name: "data", Size: 21168, MaxSize: 327680},
			},
			wantFlashUsed:   274821,
			wantFlashMax:    1310720,
			wantFlashFree:   1035899,
			wantFlashPct:    20.97,
			wantFlashStatus: StatusOK,
			wantRAMUsed:     21168,
			wantRAMMax:      327680,
			wantRAMFree:     306512,
			wantRAMPct:      6.46,
			wantRAMStatus:   StatusOK,
			wantOverall:     StatusOK,
		},
		{
			name: "avr combined data and bss plus program storage",
			sections: []SectionSize{
				{Name: "program storage", Size: 28000, MaxSize: 32256},
				{Name: "data", Size: 1000, MaxSize: 2048},
				{Name: "bss", Size: 800, MaxSize: 2048},
			},
			wantFlashUsed:   28000,
			wantFlashMax:    32256,
			wantFlashFree:   4256,
			wantFlashPct:    86.81,
			wantFlashStatus: StatusWarn,
			wantRAMUsed:     1800,
			wantRAMMax:      2048,
			wantRAMFree:     248,
			wantRAMPct:      87.89,
			wantRAMStatus:   StatusWarn,
			wantOverall:     StatusWarn,
		},
		{
			name: "esp8266 irom and dram sections keeping highest positive max_size",
			sections: []SectionSize{
				{Name: "irom", Size: 300000, MaxSize: 1044464},
				{Name: "flash_text", Size: 50000, MaxSize: 500000},
				{Name: "dram", Size: 40000, MaxSize: 80192},
				{Name: "dynamic memory", Size: 35000, MaxSize: 81920},
			},
			wantFlashUsed:   350000,
			wantFlashMax:    1044464,
			wantFlashFree:   694464,
			wantFlashPct:    33.51,
			wantFlashStatus: StatusOK,
			wantRAMUsed:     75000,
			wantRAMMax:      81920,
			wantRAMFree:     6920,
			wantRAMPct:      91.55,
			wantRAMStatus:   StatusCritical,
			wantOverall:     StatusCritical,
		},
		{
			name: "custom thresholds boundary exact ok/warn/critical",
			sections: []SectionSize{
				{Name: "flash", Size: 7999, MaxSize: 10000},
				{Name: "ram", Size: 9000, MaxSize: 10000},
			},
			cfg:             Config{WarnPct: 80, CriticalPct: 90},
			wantFlashUsed:   7999,
			wantFlashMax:    10000,
			wantFlashFree:   2001,
			wantFlashPct:    79.99,
			wantFlashStatus: StatusOK,
			wantRAMUsed:     9000,
			wantRAMMax:      10000,
			wantRAMFree:     1000,
			wantRAMPct:      90.00,
			wantRAMStatus:   StatusCritical,
			wantOverall:     StatusCritical,
		},
		{
			name: "boundary 80.00 warn and 89.99 warn",
			sections: []SectionSize{
				{Name: "flash", Size: 8000, MaxSize: 10000},
				{Name: "ram", Size: 8999, MaxSize: 10000},
			},
			wantFlashUsed:   8000,
			wantFlashMax:    10000,
			wantFlashFree:   2000,
			wantFlashPct:    80.00,
			wantFlashStatus: StatusWarn,
			wantRAMUsed:     8999,
			wantRAMMax:      10000,
			wantRAMFree:     1001,
			wantRAMPct:      89.99,
			wantRAMStatus:   StatusWarn,
			wantOverall:     StatusWarn,
		},
		{
			name: "boundary 100 and over 100 percent critical with negative free bytes",
			sections: []SectionSize{
				{Name: "flash", Size: 10000, MaxSize: 10000},
				{Name: "ram", Size: 10500, MaxSize: 10000},
			},
			wantFlashUsed:   10000,
			wantFlashMax:    10000,
			wantFlashFree:   0,
			wantFlashPct:    100.00,
			wantFlashStatus: StatusCritical,
			wantRAMUsed:     10500,
			wantRAMMax:      10000,
			wantRAMFree:     -500,
			wantRAMPct:      105.00,
			wantRAMStatus:   StatusCritical,
			wantOverall:     StatusCritical,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep, err := NewReporter(nil, nil, nil, tc.cfg)
			if err != nil {
				t.Fatalf("NewReporter() error = %v", err)
			}
			snap, err := rep.Compute(ComputeRequest{
				FQBN:     "esp32:esp32:esp32s3",
				Sections: tc.sections,
			})
			if err != nil {
				t.Fatalf("Compute() error = %v", err)
			}
			if snap.SchemaVersion != SnapshotSchemaVersion {
				t.Errorf("SchemaVersion = %d, want %d", snap.SchemaVersion, SnapshotSchemaVersion)
			}
			if snap.Flash.UsedBytes != tc.wantFlashUsed || snap.Flash.MaxBytes != tc.wantFlashMax || snap.Flash.FreeBytes != tc.wantFlashFree {
				t.Errorf("Flash bytes = (%d/%d free %d), want (%d/%d free %d)",
					snap.Flash.UsedBytes, snap.Flash.MaxBytes, snap.Flash.FreeBytes,
					tc.wantFlashUsed, tc.wantFlashMax, tc.wantFlashFree)
			}
			if snap.Flash.UsedPct != tc.wantFlashPct || snap.Flash.Status != tc.wantFlashStatus {
				t.Errorf("Flash pct/status = (%.2f, %s), want (%.2f, %s)",
					snap.Flash.UsedPct, snap.Flash.Status, tc.wantFlashPct, tc.wantFlashStatus)
			}
			if snap.RAM.UsedBytes != tc.wantRAMUsed || snap.RAM.MaxBytes != tc.wantRAMMax || snap.RAM.FreeBytes != tc.wantRAMFree {
				t.Errorf("RAM bytes = (%d/%d free %d), want (%d/%d free %d)",
					snap.RAM.UsedBytes, snap.RAM.MaxBytes, snap.RAM.FreeBytes,
					tc.wantRAMUsed, tc.wantRAMMax, tc.wantRAMFree)
			}
			if snap.RAM.UsedPct != tc.wantRAMPct || snap.RAM.Status != tc.wantRAMStatus {
				t.Errorf("RAM pct/status = (%.2f, %s), want (%.2f, %s)",
					snap.RAM.UsedPct, snap.RAM.Status, tc.wantRAMPct, tc.wantRAMStatus)
			}
			if snap.OverallStatus != tc.wantOverall {
				t.Errorf("OverallStatus = %s, want %s", snap.OverallStatus, tc.wantOverall)
			}
		})
	}
}

func TestCompute_RegexFallbackAndMixedPartial(t *testing.T) {
	esp32Out := "Sketch uses 274,821 bytes (20%) of program storage space. Maximum is 1,310,720 bytes.\n" +
		"Global variables use 21,168 bytes (6%) of dynamic memory, leaving 306,512 bytes for local variables. Maximum is 327,680 bytes.\n"

	tests := []struct {
		name            string
		sections        []SectionSize
		compilerOut     string
		wantFlashUsed   int64
		wantFlashMax    int64
		wantFlashSource string
		wantRAMUsed     int64
		wantRAMMax      int64
		wantRAMSource   string
		wantOverall     Status
	}{
		{
			name:            "full regex fallback with commas",
			sections:        nil,
			compilerOut:     esp32Out,
			wantFlashUsed:   274821,
			wantFlashMax:    1310720,
			wantFlashSource: "compiler_out",
			wantRAMUsed:     21168,
			wantRAMMax:      327680,
			wantRAMSource:   "compiler_out",
			wantOverall:     StatusOK,
		},
		{
			name: "regex without percent or leaving clause",
			compilerOut: "Sketch uses 10000 bytes of program storage space. Maximum is 32000 bytes.\n" +
				"Global variables use 1900 bytes of dynamic memory. Maximum is 2048 bytes.\n",
			wantFlashUsed:   10000,
			wantFlashMax:    32000,
			wantFlashSource: "compiler_out",
			wantRAMUsed:     1900,
			wantRAMMax:      2048,
			wantRAMSource:   "compiler_out",
			wantOverall:     StatusCritical,
		},
		{
			name: "mixed structured flash and missing ram falls back only for ram",
			sections: []SectionSize{
				{Name: "text", Size: 200000, MaxSize: 1310720},
			},
			compilerOut:     esp32Out,
			wantFlashUsed:   200000,
			wantFlashMax:    1310720,
			wantFlashSource: "sections",
			wantRAMUsed:     21168,
			wantRAMMax:      327680,
			wantRAMSource:   "compiler_out",
			wantOverall:     StatusOK,
		},
		{
			name: "structured ram with zero max_size falls back to compiler_out",
			sections: []SectionSize{
				{Name: "text", Size: 300000, MaxSize: 1310720},
				{Name: "data", Size: 999, MaxSize: 0},
			},
			compilerOut:     esp32Out,
			wantFlashUsed:   300000,
			wantFlashMax:    1310720,
			wantFlashSource: "sections",
			wantRAMUsed:     21168,
			wantRAMMax:      327680,
			wantRAMSource:   "compiler_out",
			wantOverall:     StatusOK,
		},
		{
			name:            "empty inputs yield unknown status",
			sections:        nil,
			compilerOut:     "no memory summary here",
			wantFlashSource: "none",
			wantRAMSource:   "none",
			wantOverall:     StatusUnknown,
		},
	}

	rep, err := NewReporter(nil, nil, nil, Config{})
	if err != nil {
		t.Fatalf("NewReporter() error = %v", err)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := rep.Compute(ComputeRequest{
				FQBN:        "esp32:esp32:esp32",
				Sections:    tc.sections,
				CompilerOut: tc.compilerOut,
			})
			if err != nil {
				t.Fatalf("Compute() error = %v", err)
			}
			if snap.Flash.UsedBytes != tc.wantFlashUsed || snap.Flash.MaxBytes != tc.wantFlashMax || snap.Flash.Source != tc.wantFlashSource {
				t.Errorf("Flash = (%d/%d source=%q), want (%d/%d source=%q)",
					snap.Flash.UsedBytes, snap.Flash.MaxBytes, snap.Flash.Source,
					tc.wantFlashUsed, tc.wantFlashMax, tc.wantFlashSource)
			}
			if snap.RAM.UsedBytes != tc.wantRAMUsed || snap.RAM.MaxBytes != tc.wantRAMMax || snap.RAM.Source != tc.wantRAMSource {
				t.Errorf("RAM = (%d/%d source=%q), want (%d/%d source=%q)",
					snap.RAM.UsedBytes, snap.RAM.MaxBytes, snap.RAM.Source,
					tc.wantRAMUsed, tc.wantRAMMax, tc.wantRAMSource)
			}
			if snap.OverallStatus != tc.wantOverall {
				t.Errorf("OverallStatus = %s, want %s", snap.OverallStatus, tc.wantOverall)
			}
		})
	}
}

func TestNormalizeConfig_Validation(t *testing.T) {
	invalid := []struct {
		name string
		cfg  Config
	}{
		{"negative warn", Config{WarnPct: -1, CriticalPct: 90}},
		{"warn over 100", Config{WarnPct: 101, CriticalPct: 100}},
		{"critical over 100", Config{WarnPct: 80, CriticalPct: 100.1}},
		{"warn greater than critical", Config{WarnPct: 95, CriticalPct: 90}},
		{"nan warn", Config{WarnPct: math.NaN(), CriticalPct: 90}},
		{"inf critical", Config{WarnPct: 80, CriticalPct: math.Inf(1)}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NormalizeConfig(tc.cfg); !domain.IsCode(err, domain.ErrValidation) {
				t.Fatalf("NormalizeConfig(%+v) err = %v, want VALIDATION_ERROR", tc.cfg, err)
			}
		})
	}
}

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time                         { return c.now }
func (c fixedClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func TestComputeAndPersist_DeltaAndWarnings(t *testing.T) {
	ws := t.TempDir()
	buildDir := filepath.Join(ws, "build")
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	guard, err := fsguard.NewWorkspaceGuard(ws)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	rep, err := NewReporter(guard, nil, fixedClock{now: now}, Config{})
	if err != nil {
		t.Fatal(err)
	}

	// First build: no previous snapshot -> nil deltas, no warnings.
	first, err := rep.ComputeAndPersist(ComputeRequest{
		FQBN:      "esp32:esp32:esp32",
		BuildPath: buildDir,
		Sections: []SectionSize{
			{Name: "text", Size: 200000, MaxSize: 1000000},
			{Name: "data", Size: 20000, MaxSize: 100000},
		},
	})
	if err != nil {
		t.Fatalf("first ComputeAndPersist() error = %v", err)
	}
	if first.Flash.DeltaBytes != nil || first.RAM.DeltaBytes != nil {
		t.Fatalf("expected nil deltas on first build, got flash=%v ram=%v", first.Flash.DeltaBytes, first.RAM.DeltaBytes)
	}
	if len(first.Warnings) != 0 {
		t.Fatalf("expected no warnings on first build, got %v", first.Warnings)
	}

	// Second build: deltas computed vs first.
	second, err := rep.ComputeAndPersist(ComputeRequest{
		FQBN:      "esp32:esp32:esp32",
		BuildPath: buildDir,
		Sections: []SectionSize{
			{Name: "text", Size: 205000, MaxSize: 1000000},
			{Name: "data", Size: 19000, MaxSize: 100000},
		},
	})
	if err != nil {
		t.Fatalf("second ComputeAndPersist() error = %v", err)
	}
	if second.Flash.DeltaBytes == nil || *second.Flash.DeltaBytes != 5000 {
		t.Fatalf("Flash.DeltaBytes = %v, want 5000", second.Flash.DeltaBytes)
	}
	if second.RAM.DeltaBytes == nil || *second.RAM.DeltaBytes != -1000 {
		t.Fatalf("RAM.DeltaBytes = %v, want -1000", second.RAM.DeltaBytes)
	}
	if second.Flash.DeltaPct == nil || *second.Flash.DeltaPct != 0.5 {
		t.Fatalf("Flash.DeltaPct = %v, want 0.5", second.Flash.DeltaPct)
	}
	if second.RAM.DeltaPct == nil || *second.RAM.DeltaPct != -1 {
		t.Fatalf("RAM.DeltaPct = %v, want -1", second.RAM.DeltaPct)
	}

	// ReadCached matches persisted second build.
	cached, err := rep.ReadCached(buildDir)
	if err != nil {
		t.Fatalf("ReadCached() error = %v", err)
	}
	if cached.Flash.UsedBytes != 205000 || cached.RAM.UsedBytes != 19000 {
		t.Fatalf("ReadCached() got flash=%d ram=%d, want 205000/19000", cached.Flash.UsedBytes, cached.RAM.UsedBytes)
	}

	// Corrupt snapshot tolerated with warning on ComputeAndPersist, rejected with ErrParseJSON on ReadCached.
	snapPath := filepath.Join(buildDir, SnapshotFilename)
	if err := os.WriteFile(snapPath, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := rep.ReadCached(buildDir); !domain.IsCode(err, domain.ErrParseJSON) {
		t.Fatalf("ReadCached(corrupt) err = %v, want PARSE_JSON_ERROR", err)
	}
	third, err := rep.ComputeAndPersist(ComputeRequest{
		FQBN:      "esp32:esp32:esp32",
		BuildPath: buildDir,
		Sections: []SectionSize{
			{Name: "text", Size: 210000, MaxSize: 1000000},
		},
	})
	if err != nil {
		t.Fatalf("third ComputeAndPersist(corrupt prev) error = %v", err)
	}
	if len(third.Warnings) == 0 {
		t.Fatalf("expected warning when previous snapshot was corrupt")
	}
	if third.Flash.DeltaBytes != nil {
		t.Fatalf("expected nil delta when previous snapshot was corrupt, got %v", third.Flash.DeltaBytes)
	}

	// Wrong schema_version tolerated with warning on ComputeAndPersist, rejected with ErrParseJSON on ReadCached.
	if err := os.WriteFile(snapPath, []byte(`{"schema_version": 99}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := rep.ReadCached(buildDir); !domain.IsCode(err, domain.ErrParseJSON) {
		t.Fatalf("ReadCached(wrong schema) err = %v, want PARSE_JSON_ERROR", err)
	}
	fourth, err := rep.ComputeAndPersist(ComputeRequest{
		FQBN:      "esp32:esp32:esp32",
		BuildPath: buildDir,
		Sections: []SectionSize{
			{Name: "text", Size: 220000, MaxSize: 1000000},
		},
	})
	if err != nil {
		t.Fatalf("fourth ComputeAndPersist(wrong schema prev) error = %v", err)
	}
	if len(fourth.Warnings) == 0 || !strings.Contains(strings.ToLower(fourth.Warnings[0]), "schema") {
		t.Fatalf("expected schema warning, got %v", fourth.Warnings)
	}
}

func TestReadCached_MissingExtraRootAndEscape(t *testing.T) {
	ws := t.TempDir()
	extra := t.TempDir()
	outside := t.TempDir()

	wsGuard, err := fsguard.NewWorkspaceGuard(ws)
	if err != nil {
		t.Fatal(err)
	}
	extraGuard, err := fsguard.NewReadOnlyRootGuard(extra)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := NewReporter(wsGuard, []*fsguard.ReadOnlyRootGuard{extraGuard}, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}

	// Missing snapshot in workspace build dir -> ErrValidation.
	emptyBuild := filepath.Join(ws, "empty")
	if err := os.MkdirAll(emptyBuild, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := rep.ReadCached(emptyBuild); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadCached(missing) err = %v, want VALIDATION_ERROR", err)
	}

	// Snapshot in extra read-only root -> succeeds for ReadCached, fails with ErrWorkspaceEscape for ComputeAndPersist.
	extraBuild := filepath.Join(extra, "extbuild")
	if err := os.MkdirAll(extraBuild, 0o755); err != nil {
		t.Fatal(err)
	}
	extraSnap := `{"schema_version":1,"fqbn":"arduino:avr:uno","flash":{"used_bytes":100,"max_bytes":1000,"free_bytes":900,"used_pct":10,"status":"ok","source":"sections"},"ram":{"used_bytes":50,"max_bytes":500,"free_bytes":450,"used_pct":10,"status":"ok","source":"sections"},"overall_status":"ok","warn_pct":80,"critical_pct":90}`
	if err := os.WriteFile(filepath.Join(extraBuild, SnapshotFilename), []byte(extraSnap), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := rep.ReadCached(extraBuild)
	if err != nil {
		t.Fatalf("ReadCached(extraBuild) error = %v", err)
	}
	if got.FQBN != "arduino:avr:uno" || got.Flash.UsedBytes != 100 {
		t.Fatalf("unexpected extra root snapshot: %+v", got)
	}
	if _, err := rep.ComputeAndPersist(ComputeRequest{FQBN: "arduino:avr:uno", BuildPath: extraBuild}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("ComputeAndPersist(extraBuild) err = %v, want WORKSPACE_ESCAPE", err)
	}

	// Outside both workspace and extra roots -> ErrWorkspaceEscape.
	if _, err := rep.ReadCached(outside); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("ReadCached(outside) err = %v, want WORKSPACE_ESCAPE", err)
	}

	// Non-regular directory occupying snapshot filename -> rejected.
	dirBuild := filepath.Join(ws, "dirsnap")
	if err := os.MkdirAll(filepath.Join(dirBuild, SnapshotFilename), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := rep.ComputeAndPersist(ComputeRequest{FQBN: "arduino:avr:uno", BuildPath: dirBuild}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ComputeAndPersist(dir at snapshot path) err = %v, want VALIDATION_ERROR", err)
	}
	if _, err := rep.ReadCached(dirBuild); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadCached(dir at snapshot path) err = %v, want VALIDATION_ERROR", err)
	}

	// Symlink occupying snapshot filename (best-effort on Windows without privilege).
	symBuild := filepath.Join(ws, "symsnap")
	if err := os.MkdirAll(symBuild, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outside, "secret.json")
	if err := os.WriteFile(target, []byte(extraSnap), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(symBuild, SnapshotFilename)
	if err := os.Symlink(target, linkPath); err != nil {
		t.Logf("skipping symlink test on this host (privilege required): %v", err)
		return
	}
	if _, err := rep.ComputeAndPersist(ComputeRequest{FQBN: "arduino:avr:uno", BuildPath: symBuild}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("ComputeAndPersist(symlink) err = %v, want WORKSPACE_ESCAPE", err)
	}
	if _, err := rep.ReadCached(symBuild); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("ReadCached(symlink) err = %v, want WORKSPACE_ESCAPE", err)
	}
}

func TestMemReport_RodataNegativeSectionsExtremePctAndTailFallback(t *testing.T) {
	rep, err := NewReporter(nil, nil, fixedClock{now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}, Config{})
	if err != nil {
		t.Fatal(err)
	}

	// rodata belongs in Flash, not RAM; negative section sizes are ignored.
	snap, err := rep.Compute(ComputeRequest{
		FQBN: "esp32:esp32:esp32",
		Sections: []SectionSize{
			{Name: "text", Size: 1000, MaxSize: 10000},
			{Name: ".rodata", Size: 500, MaxSize: 10000},
			{Name: "flash_rodata", Size: 200, MaxSize: 10000},
			{Name: "custom_metadata", Size: 9999, MaxSize: 10000},
			{Name: "data", Size: 300, MaxSize: 5000},
			{Name: "bss", Size: -100, MaxSize: 5000},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Flash.UsedBytes != 1700 {
		t.Fatalf("Flash.UsedBytes = %d, want 1700 (text+rodata+flash_rodata)", snap.Flash.UsedBytes)
	}
	if snap.RAM.UsedBytes != 300 {
		t.Fatalf("RAM.UsedBytes = %d, want 300 (data only; no rodata, no custom_metadata, no negative bss)", snap.RAM.UsedBytes)
	}

	// Trailing-window regex fallback: summary near start of >16 KiB compilerOut still found.
	earlySummary := "Sketch uses 12,345 bytes (10%) of program storage space. Maximum is 123,456 bytes.\n" +
		"Global variables use 1,234 bytes (5%) of dynamic memory, leaving 23,456 bytes for local variables. Maximum is 24,690 bytes.\n" +
		strings.Repeat("noise line\n", 2000)
	snapEarly, err := rep.Compute(ComputeRequest{
		FQBN:        "esp32:esp32:esp32",
		CompilerOut: earlySummary,
	})
	if err != nil {
		t.Fatal(err)
	}
	if snapEarly.Flash.UsedBytes != 12345 || snapEarly.RAM.UsedBytes != 1234 {
		t.Fatalf("expected full fallback to match early summary, got flash=%d ram=%d", snapEarly.Flash.UsedBytes, snapEarly.RAM.UsedBytes)
	}

	// Persisted snapshot with extreme 1e307 used_pct rejected by ReadCached and ignored with warning on ComputeAndPersist.
	ws := t.TempDir()
	buildDir := filepath.Join(ws, "build")
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wsGuard, err := fsguard.NewWorkspaceGuard(ws)
	if err != nil {
		t.Fatal(err)
	}
	diskRep, err := NewReporter(wsGuard, nil, fixedClock{now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	extremeJSON := `{"schema_version":1,"fqbn":"esp32:esp32:esp32","flash":{"used_bytes":100,"max_bytes":1000,"used_pct":1e307,"source":"sections"},"ram":{"used_bytes":10,"max_bytes":100,"used_pct":10,"source":"sections"}}`
	if err := os.WriteFile(filepath.Join(buildDir, SnapshotFilename), []byte(extremeJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := diskRep.ReadCached(buildDir); !domain.IsCode(err, domain.ErrParseJSON) {
		t.Fatalf("ReadCached(1e307 used_pct) err = %v, want PARSE_JSON_ERROR", err)
	}
	afterExtreme, err := diskRep.ComputeAndPersist(ComputeRequest{
		FQBN:      "esp32:esp32:esp32",
		BuildPath: buildDir,
		Sections:  []SectionSize{{Name: "text", Size: 200, MaxSize: 1000}},
	})
	if err != nil {
		t.Fatalf("ComputeAndPersist(extreme prev) error = %v", err)
	}
	if len(afterExtreme.Warnings) == 0 || afterExtreme.Flash.DeltaPct != nil {
		t.Fatalf("expected warning and nil delta after extreme persisted used_pct, got %+v", afterExtreme)
	}

	// resolveReadBuildDir must propagate non-ErrWorkspaceEscape error from extra root immediately.
	extra := t.TempDir()
	extraFile := filepath.Join(extra, "regular.txt")
	if err := os.WriteFile(extraFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	extraGuard, err := fsguard.NewReadOnlyRootGuard(extra)
	if err != nil {
		t.Fatal(err)
	}
	repWithExtra, err := NewReporter(wsGuard, []*fsguard.ReadOnlyRootGuard{extraGuard}, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repWithExtra.ReadCached(extraFile); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadCached(regular file in extra root) err = %v, want VALIDATION_ERROR", err)
	}
}

func TestReadSnapshotFromRoot(t *testing.T) {
	ws := t.TempDir()
	buildDir := filepath.Join(ws, "build")
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	validJSON := `{"schema_version":1,"fqbn":"esp32:esp32:esp32s3","flash":{"used_bytes":1000,"max_bytes":10000,"free_bytes":9000,"used_pct":10,"status":"ok","source":"sections"},"ram":{"used_bytes":200,"max_bytes":2000,"free_bytes":1800,"used_pct":10,"status":"ok","source":"sections"},"overall_status":"ok","warn_pct":80,"critical_pct":90}`
	if err := os.WriteFile(filepath.Join(buildDir, SnapshotFilename), []byte(validJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Valid relative path inside root.
	snap, err := ReadSnapshotFromRoot(root, filepath.Join("build", SnapshotFilename))
	if err != nil {
		t.Fatalf("ReadSnapshotFromRoot() unexpected error: %v", err)
	}
	if snap.FQBN != "esp32:esp32:esp32s3" || snap.Flash.UsedBytes != 1000 || snap.RAM.UsedBytes != 200 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// Nil root rejected.
	if _, err := ReadSnapshotFromRoot(nil, SnapshotFilename); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadSnapshotFromRoot(nil) err = %v, want ErrValidation", err)
	}

	// Empty relPath rejected.
	if _, err := ReadSnapshotFromRoot(root, ""); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadSnapshotFromRoot(empty) err = %v, want ErrValidation", err)
	}

	// Missing file returns os.ErrNotExist.
	if _, err := ReadSnapshotFromRoot(root, "missing.json"); !os.IsNotExist(err) && !strings.Contains(strings.ToLower(err.Error()), "not exist") && !strings.Contains(strings.ToLower(err.Error()), "cannot find") {
		t.Fatalf("ReadSnapshotFromRoot(missing) err = %v, want os.ErrNotExist", err)
	}

	// Traversal outside root rejected.
	if _, err := ReadSnapshotFromRoot(root, filepath.Join("..", "outside.json")); err == nil {
		t.Fatalf("ReadSnapshotFromRoot(traversal) succeeded, want error")
	}

	// Directory rejected.
	dirPath := filepath.Join(ws, "dir.json")
	if err := os.MkdirAll(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSnapshotFromRoot(root, "dir.json"); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadSnapshotFromRoot(dir) err = %v, want ErrValidation", err)
	}

	// Symlink rejected (best-effort on Windows).
	outside := t.TempDir()
	extFile := filepath.Join(outside, "ext.json")
	if err := os.WriteFile(extFile, []byte(validJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(ws, "link.json")
	if err := os.Symlink(extFile, linkPath); err == nil {
		if _, err := ReadSnapshotFromRoot(root, "link.json"); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			t.Fatalf("ReadSnapshotFromRoot(symlink) err = %v, want ErrWorkspaceEscape", err)
		}
	}
}
