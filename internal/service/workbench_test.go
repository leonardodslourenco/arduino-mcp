package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/crash"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
	"github.com/leonardodslourenco/arduino-mcp/internal/memreport"
	"github.com/leonardodslourenco/arduino-mcp/internal/serialmon"
)

type wbFixedClock struct{ now time.Time }

func (c wbFixedClock) Now() time.Time                         { return c.now }
func (c wbFixedClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func newTestWorkbenchService(t *testing.T, wsRoots []string, cli arduino.Client, dec crash.Decoder) *DoctorService {
	t.Helper()
	wsSet, err := fsguard.NewWorkspaceSet(wsRoots, fsguard.WorkspaceSourceFlag, true)
	if err != nil {
		t.Fatalf("NewWorkspaceSet: %v", err)
	}
	clk := wbFixedClock{now: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}
	memRep, err := memreport.NewReporter(wsSet, nil, clk, memreport.Config{})
	if err != nil {
		t.Fatalf("NewReporter: %v", err)
	}
	svc, err := NewDoctorService(Deps{
		CLI:       cli,
		Artifacts: artifacts.NewResolver(wsSet, nil, clk),
		Crash:     dec,
		Serial:    serialmon.NewPortCoordinator(&fakeSerialOpener{}, serialmon.WithClock(clk)),
		Memory:    memRep,
		Workspace: wsSet,
		Clock:     clk,
	})
	if err != nil {
		t.Fatalf("NewDoctorService: %v", err)
	}
	return svc
}

func writeBuildSidecars(t *testing.T, wsRoot, buildName, fqbn string, measuredAt time.Time, sections []memreport.SectionSize, manifest *artifacts.BuildManifest) {
	t.Helper()
	dir := filepath.Join(wsRoot, ".arduino-mcp", "build", buildName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	delta := int64(512)
	snap := memreport.Snapshot{
		SchemaVersion: memreport.SnapshotSchemaVersion,
		FQBN:          fqbn,
		BuildPath:     dir,
		MeasuredAtUTC: measuredAt.UTC(),
		Flash: memreport.Usage{
			UsedBytes:  400000,
			MaxBytes:   1310720,
			FreeBytes:  910720,
			UsedPct:    30.52,
			Status:     memreport.StatusOK,
			DeltaBytes: &delta,
			Source:     "sections",
		},
		RAM: memreport.Usage{
			UsedBytes: 42000,
			MaxBytes:  327680,
			FreeBytes: 285680,
			UsedPct:   12.82,
			Status:    memreport.StatusOK,
			Source:    "sections",
		},
		OverallStatus: memreport.StatusOK,
		Sections:      sections,
		WarnPct:       80,
		CriticalPct:   90,
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, memreport.SnapshotFilename), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if manifest != nil {
		mData, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, artifacts.ManifestFilename), mData, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCrashDecode_WorkspaceFramesAndDeepClonedCache(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	sketchDir := filepath.Join(ws, "sketches", "sensor")
	if err := os.MkdirAll(sketchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	inWorkspaceFile := filepath.Join(sketchDir, "sensor.ino")
	if err := os.WriteFile(inWorkspaceFile, []byte("void setup() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "lib.cpp")
	if err := os.WriteFile(outsideFile, []byte("void ext() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingFile := filepath.Join(sketchDir, "missing.cpp")

	canonicalInWS, err := filepath.EvalSymlinks(inWorkspaceFile)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	wantURI, err := fsguard.FormatFileURI(canonicalInWS)
	if err != nil {
		t.Fatalf("FormatFileURI: %v", err)
	}

	dec := &fakeCrashDecoder{
		res: &crash.DecodeResult{
			Symbolicated: true,
			Crash: crash.ParsedCrash{
				Type:       crash.CrashTypeGuruMeditation,
				Arch:       domain.ArchESP32Xtensa,
				RawExcerpt: "Guru Meditation Error: Core 1 panic'ed (LoadProhibited)",
				Registers:  map[string]string{"PC": "0x42001234"},
			},
			Frames: []crash.DecodedFrame{
				{Index: 0, Address: "0x42001234", Function: "readSensor", File: inWorkspaceFile, Line: 42, Resolved: true},
				{Index: 1, Address: "0x42001300", Function: "extCall", File: outsideFile, Line: 10, Resolved: true},
				{Index: 2, Address: "0x42001400", Function: "goneFunc", File: missingFile, Line: 8, Resolved: true},
				{Index: 3, Address: "0x42001500", Function: "relFrame", File: "sensor.ino", Line: 55, Resolved: true},
				{Index: 4, Address: "0x42001600", Function: "??", File: "??", Line: 0, Resolved: false},
			},
			Warnings: []string{"w1"},
		},
	}

	svc := newTestWorkbenchService(t, []string{ws}, &fakeCLI{}, dec)
	out, err := svc.CrashDecode(context.Background(), CrashDecodeInput{
		SketchPath: sketchDir,
		CrashLog:   "Guru Meditation Error: Core 1 panic'ed (LoadProhibited)",
	})
	if err != nil {
		t.Fatalf("CrashDecode error: %v", err)
	}
	if len(out.WorkspaceFrames) != 2 {
		t.Fatalf("len(WorkspaceFrames) = %d, want 2: %+v", len(out.WorkspaceFrames), out.WorkspaceFrames)
	}
	if out.WorkspaceFrames[0].FrameIndex != 0 || out.WorkspaceFrames[0].FileURI != wantURI || out.WorkspaceFrames[0].Line != 42 {
		t.Fatalf("unexpected WorkspaceFrames[0]: %+v (want URI %q)", out.WorkspaceFrames[0], wantURI)
	}
	if out.WorkspaceFrames[1].FrameIndex != 3 || out.WorkspaceFrames[1].FileURI != wantURI || out.WorkspaceFrames[1].Line != 55 {
		t.Fatalf("unexpected WorkspaceFrames[1]: %+v (want URI %q)", out.WorkspaceFrames[1], wantURI)
	}

	// Mutate caller's returned CrashDecodeOutput and verify cached snapshot is unaffected.
	out.Frames[0].Function = "MUTATED"
	out.Crash.Registers["PC"] = "0xDEADBEEF"
	out.Warnings[0] = "MUTATED"
	out.WorkspaceFrames[0].FileURI = "file:///evil"

	snap, err := svc.WorkbenchSnapshot(context.Background(), WorkbenchSnapshotInput{})
	if err != nil {
		t.Fatalf("WorkbenchSnapshot error: %v", err)
	}
	if snap.LastCrash == nil {
		t.Fatal("expected LastCrash to be populated")
	}
	if snap.LastCrash.Frames[0].Function != "readSensor" {
		t.Fatalf("cached frame mutated: %q", snap.LastCrash.Frames[0].Function)
	}
	if snap.LastCrash.Crash.Registers["PC"] != "0x42001234" {
		t.Fatalf("cached register mutated: %q", snap.LastCrash.Crash.Registers["PC"])
	}
	if snap.LastCrash.Warnings[0] != "w1" {
		t.Fatalf("cached warnings mutated: %v", snap.LastCrash.Warnings)
	}
	if snap.LastCrash.WorkspaceFrames[0].FileURI != wantURI {
		t.Fatalf("cached WorkspaceFrames mutated: %q", snap.LastCrash.WorkspaceFrames[0].FileURI)
	}

	// Concurrent CrashDecode + WorkbenchSnapshot race test.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = svc.CrashDecode(context.Background(), CrashDecodeInput{
				SketchPath: sketchDir,
				CrashLog:   "Guru Meditation Error",
			})
		}()
		go func() {
			defer wg.Done()
			_, _ = svc.WorkbenchSnapshot(context.Background(), WorkbenchSnapshotInput{})
		}()
	}
	wg.Wait()
}

func TestWorkbenchSnapshot_BoundsScanDegradationAndBudget(t *testing.T) {
	ws := t.TempDir()
	baseTime := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)

	// Create 35 build dirs (exceeds 32 scan cap per root and 16 returned builds cap).
	manySections := make([]memreport.SectionSize, 30)
	for i := range manySections {
		manySections[i] = memreport.SectionSize{Name: fmt.Sprintf(".sec%d", i), Size: int64(i * 100), MaxSize: 100000}
	}
	for i := 0; i < 35; i++ {
		name := fmt.Sprintf("build-%02d", i)
		manifest := &artifacts.BuildManifest{
			SchemaVersion: artifacts.ManifestSchemaVersion,
			SketchRelPath: fmt.Sprintf("sketches/s%02d", i),
			FQBN:          "esp32:esp32:esp32s3",
			ELFRelPath:    "app.ino.elf",
			ELFSHA256:     "deadbeef",
			ELFSizeBytes:  123456,
			BuiltAtUTC:    baseTime.Add(time.Duration(i) * time.Minute),
			Sources:       []artifacts.SourceFileDigest{},
		}
		writeBuildSidecars(t, ws, name, "esp32:esp32:esp32s3", baseTime.Add(time.Duration(i)*time.Minute), manySections, manifest)
	}

	// Add a corrupt memory snapshot entry and a symlink entry to verify graceful skipping.
	corruptDir := filepath.Join(ws, ".arduino-mcp", "build", "00-corrupt")
	if err := os.MkdirAll(corruptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, memreport.SnapshotFilename), []byte("{bad json"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	symTarget := filepath.Join(outside, "extbuild")
	if err := os.MkdirAll(symTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(symTarget, filepath.Join(ws, ".arduino-mcp", "build", "00-symlink"))

	// Create oversized lists (60 cores, 60 libs, 40 ports).
	cores := make([]arduino.InstalledCore, 60)
	for i := range cores {
		cores[i] = arduino.InstalledCore{ID: fmt.Sprintf("vendor:arch%d", i), Name: strings.Repeat("C", 40)}
	}
	libs := make([]arduino.InstalledLibrary, 60)
	for i := range libs {
		libs[i] = arduino.InstalledLibrary{Name: fmt.Sprintf("Lib%02d", i), Version: "1.0.0"}
	}
	ports := make([]arduino.DetectedPort, 40)
	for i := range ports {
		ports[i] = arduino.DetectedPort{Address: fmt.Sprintf("COM%d", i+1), Label: fmt.Sprintf("Port %d", i+1)}
	}

	dec := &fakeCrashDecoder{
		res: &crash.DecodeResult{
			Symbolicated: true,
			Crash:        crash.ParsedCrash{Type: crash.CrashTypeGuruMeditation, Arch: domain.ArchESP32Xtensa},
			Frames:       make([]crash.DecodedFrame, 80),
		},
	}
	for i := range dec.res.Frames {
		dec.res.Frames[i] = crash.DecodedFrame{Index: i, Address: fmt.Sprintf("0x4200%04x", i), Function: "f"}
	}

	cli := &fakeCLI{
		coreListFn:  func(context.Context) ([]arduino.InstalledCore, error) { return cores, nil },
		libListFn:   func(context.Context, arduino.LibListRequest) ([]arduino.InstalledLibrary, error) { return libs, nil },
		boardListFn: func(context.Context) ([]arduino.DetectedPort, error) { return ports, nil },
	}

	svc := newTestWorkbenchService(t, []string{ws}, cli, dec)
	// Seed lastCrash with 80 frames (parse-only won't hit decoder, so use symbolicated).
	sketchDir := filepath.Join(ws, "sketches", "s00")
	if err := os.MkdirAll(sketchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CrashDecode(context.Background(), CrashDecodeInput{
		SketchPath: sketchDir,
		CrashLog:   "Guru Meditation Error",
	}); err != nil {
		t.Fatalf("CrashDecode seed error: %v", err)
	}

	snap, err := svc.WorkbenchSnapshot(context.Background(), WorkbenchSnapshotInput{Refresh: true})
	if err != nil {
		t.Fatalf("WorkbenchSnapshot error: %v", err)
	}
	if len(snap.Builds) > maxWorkbenchBuilds {
		t.Fatalf("len(Builds) = %d, want <= %d", len(snap.Builds), maxWorkbenchBuilds)
	}
	if len(snap.Cores) > maxWorkbenchCores {
		t.Fatalf("len(Cores) = %d, want <= %d", len(snap.Cores), maxWorkbenchCores)
	}
	if len(snap.Libraries) > maxWorkbenchLibraries {
		t.Fatalf("len(Libraries) = %d, want <= %d", len(snap.Libraries), maxWorkbenchLibraries)
	}
	if len(snap.Ports) > maxWorkbenchPorts {
		t.Fatalf("len(Ports) = %d, want <= %d", len(snap.Ports), maxWorkbenchPorts)
	}
	if snap.LastCrash == nil || len(snap.LastCrash.Frames) > maxWorkbenchCrashFrames {
		t.Fatalf("expected LastCrash frames <= %d", maxWorkbenchCrashFrames)
	}
	for _, b := range snap.Builds {
		if len(b.Sections) > maxWorkbenchSectionsPerBuild {
			t.Fatalf("build %s sections = %d, want <= %d", b.BuildID, len(b.Sections), maxWorkbenchSectionsPerBuild)
		}
	}
	if len(snap.Builds) >= 2 && snap.Builds[0].MeasuredAtUTC.Before(snap.Builds[1].MeasuredAtUTC) {
		t.Fatalf("expected builds sorted newest first: %v before %v", snap.Builds[0].MeasuredAtUTC, snap.Builds[1].MeasuredAtUTC)
	}
	if len(snap.Warnings) == 0 {
		t.Fatal("expected warnings for skipped/truncated items")
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxWorkbenchSnapshotBytes {
		t.Fatalf("snapshot JSON %d bytes exceeds budget %d", len(raw), maxWorkbenchSnapshotBytes)
	}
}

func TestWorkbenchSnapshot_GracefulDegradationAndHardBudgetTrim(t *testing.T) {
	ws := t.TempDir()
	hugeLibs := make([]arduino.InstalledLibrary, 50)
	hugeText := strings.Repeat("L", 7000)
	for i := range hugeLibs {
		hugeLibs[i] = arduino.InstalledLibrary{Name: fmt.Sprintf("HugeLib%02d", i), Sentence: hugeText}
	}
	cli := &fakeCLI{
		boardListFn: func(context.Context) ([]arduino.DetectedPort, error) {
			return nil, errors.New("board_list unavailable")
		},
		libListFn: func(context.Context, arduino.LibListRequest) ([]arduino.InstalledLibrary, error) {
			return hugeLibs, nil
		},
		coreListFn: func(context.Context) ([]arduino.InstalledCore, error) {
			return nil, errors.New("core_list unavailable")
		},
	}

	svc := newTestWorkbenchService(t, []string{ws}, cli, &fakeCrashDecoder{})
	snap, err := svc.WorkbenchSnapshot(context.Background(), WorkbenchSnapshotInput{})
	if err != nil {
		t.Fatalf("WorkbenchSnapshot should degrade gracefully, got err: %v", err)
	}
	if !snap.Truncated {
		t.Fatal("expected Truncated=true when payload exceeds 256 KiB")
	}
	if len(snap.Warnings) < 2 {
		t.Fatalf("expected warnings for CLI errors and budget trim, got: %v", snap.Warnings)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxWorkbenchSnapshotBytes {
		t.Fatalf("trimmed snapshot JSON %d bytes exceeds budget %d", len(raw), maxWorkbenchSnapshotBytes)
	}
}

func TestWorkbenchDemoData(t *testing.T) {
	ws := t.TempDir()
	svc := newTestWorkbenchService(t, []string{ws}, &fakeCLI{}, &fakeCrashDecoder{})

	d1, err := svc.WorkbenchDemoData(context.Background())
	if err != nil {
		t.Fatalf("WorkbenchDemoData error: %v", err)
	}
	d2, err := svc.WorkbenchDemoData(context.Background())
	if err != nil {
		t.Fatalf("second WorkbenchDemoData error: %v", err)
	}

	if !d1.Demo {
		t.Fatal("expected Demo=true")
	}
	if len(d1.Builds) < 2 {
		t.Fatalf("expected multiple synthetic builds for delta switcher, got %d", len(d1.Builds))
	}
	if d1.LastCrash == nil || !d1.LastCrash.Symbolicated || len(d1.LastCrash.Frames) == 0 {
		t.Fatalf("expected symbolicated synthetic crash backtrace, got %+v", d1.LastCrash)
	}
	if len(d1.LastCrash.WorkspaceFrames) != 0 {
		t.Fatalf("demo data must not emit host disk workspace_frames: %+v", d1.LastCrash.WorkspaceFrames)
	}

	b1, err := json.Marshal(d1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(d2)
	if err != nil {
		t.Fatal(err)
	}
	if string(b1) != string(b2) {
		t.Fatal("WorkbenchDemoData must be deterministic across calls")
	}
	if strings.Contains(string(b1), "file://") {
		t.Fatalf("demo data must not contain file:// URIs: %s", string(b1))
	}
	if len(b1) > maxWorkbenchSnapshotBytes {
		t.Fatalf("demo JSON %d bytes exceeds budget %d", len(b1), maxWorkbenchSnapshotBytes)
	}

	// Canceled context respected.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.WorkbenchDemoData(ctx); err == nil {
		t.Fatal("expected error for canceled context")
	}
}
