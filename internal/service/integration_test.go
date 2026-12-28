//go:build integration

package service_test

import (
	"context"
	"debug/elf"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/crash"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
	"github.com/leonardodslourenco/arduino-mcp/internal/memreport"
	"github.com/leonardodslourenco/arduino-mcp/internal/serialmon"
	"github.com/leonardodslourenco/arduino-mcp/internal/service"
)

const (
	integrationAVRFQBN   = "arduino:avr:uno"
	integrationESP32FQBN = "esp32:esp32:esp32"
)

type realIntegrationEnv struct {
	wsRoot   string
	wsSet    *fsguard.WorkspaceSet
	resolver *artifacts.Resolver
	svc      *service.DoctorService
}

func newRealIntegrationEnv(t *testing.T) *realIntegrationEnv {
	t.Helper()
	if _, err := exec.LookPath("arduino-cli"); err != nil {
		t.Skip("arduino-cli not found on PATH; skipping integration test")
	}

	wsRoot := t.TempDir()
	wsSet, err := fsguard.NewWorkspaceSet([]string{wsRoot}, fsguard.WorkspaceSourceFlag, true)
	if err != nil {
		t.Fatalf("NewWorkspaceSet: %v", err)
	}

	clock := domain.RealClock{}
	runner := execx.NewOSRunner(clock)
	cli := arduino.NewCLIAdapter(runner, wsSet, "", clock)
	artResolver := artifacts.NewResolver(wsSet, nil, clock)
	tcResolver := crash.NewPackageToolchainResolver(crash.NewCachedDataDirProvider(
		crash.DataDirProviderFunc(func(ctx context.Context) (string, error) {
			dump, dumpErr := cli.ConfigDump(ctx)
			if dumpErr != nil {
				return "", dumpErr
			}
			if dump == nil {
				return "", nil
			}
			return dump.DataDir, nil
		}),
		60*time.Second,
		clock,
	))
	crashDecoder := crash.NewAddr2LineDecoder(artResolver, tcResolver, runner)
	serialCoord := serialmon.NewPortCoordinator(serialmon.NewRealSerialOpener(), serialmon.WithClock(clock))
	memReporter, err := memreport.NewReporter(wsSet, nil, clock, memreport.Config{})
	if err != nil {
		t.Fatalf("NewReporter: %v", err)
	}

	svc, err := service.NewDoctorService(service.Deps{
		CLI:       cli,
		Artifacts: artResolver,
		Crash:     crashDecoder,
		Serial:    serialCoord,
		Memory:    memReporter,
		Workspace: wsSet,
		Clock:     clock,
		CLIBinary: "arduino-cli",
		MemConfig: memreport.Config{},
	})
	if err != nil {
		t.Fatalf("NewDoctorService: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.CloseAll(cleanupCtx)
	})

	return &realIntegrationEnv{
		wsRoot:   wsRoot,
		wsSet:    wsSet,
		resolver: artResolver,
		svc:      svc,
	}
}

func hasCore(cores []arduino.InstalledCore, id string) bool {
	for _, c := range cores {
		if strings.EqualFold(c.ID, id) {
			return true
		}
	}
	return false
}

func TestDoctorService_IntegrationAVRCompileFreshnessAndMemoryDelta(t *testing.T) {
	env := newRealIntegrationEnv(t)

	listCtx, listCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer listCancel()
	coreOut, err := env.svc.CoreList(listCtx, service.CoreListInput{Refresh: true})
	if err != nil {
		t.Fatalf("CoreList failed: %v", err)
	}
	if !hasCore(coreOut.Cores, "arduino:avr") {
		t.Skip("arduino:avr core not installed locally; skipping AVR service integration test")
	}

	sketchDir := filepath.Join(env.wsRoot, "ServiceAVR")
	buildDir := filepath.Join(env.wsRoot, "build-service-avr")
	if err := os.MkdirAll(sketchDir, 0o755); err != nil {
		t.Fatalf("mkdir sketch dir: %v", err)
	}
	sketchFile := filepath.Join(sketchDir, "ServiceAVR.ino")

	sketchV1 := `void setup() {
  Serial.begin(9600);
  Serial.println("v1");
}

void loop() {
  delay(500);
}
`
	if err := os.WriteFile(sketchFile, []byte(sketchV1), 0o600); err != nil {
		t.Fatalf("write sketch v1: %v", err)
	}

	// 1. First compile: ELF exists and SHA-256 manifest is recorded.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel1()
	compile1, err := env.svc.SketchCompile(ctx1, service.CompileInput{
		SketchPath:     sketchDir,
		BuildPath:      buildDir,
		FQBN:           integrationAVRFQBN,
		TimeoutSeconds: 120,
	})
	if err != nil {
		t.Fatalf("SketchCompile #1 failed: %v", err)
	}
	if !compile1.Success {
		t.Fatalf("SketchCompile #1 returned success=false: out=%s err=%s", compile1.CompilerOut, compile1.CompilerErr)
	}
	if compile1.Manifest == nil || strings.TrimSpace(compile1.Manifest.ELFSHA256) == "" {
		t.Fatalf("expected recorded manifest with ELF SHA-256, got %+v (warnings=%v)", compile1.Manifest, compile1.Warnings)
	}
	elfPath := filepath.Join(buildDir, filepath.FromSlash(compile1.Manifest.ELFRelPath))
	if fi, statErr := os.Stat(elfPath); statErr != nil || fi.Size() == 0 {
		t.Fatalf("expected non-empty ELF at %q: err=%v", elfPath, statErr)
	}

	// 2. Verify freshness check reports fresh immediately after build #1.
	fresh1, err := env.resolver.Resolve(ctx1, artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      integrationAVRFQBN,
	})
	if err != nil {
		t.Fatalf("Resolve #1 failed: %v", err)
	}
	if fresh1.Freshness != artifacts.FreshnessFresh {
		t.Fatalf("freshness after build #1 = %q, want %q", fresh1.Freshness, artifacts.FreshnessFresh)
	}

	// 3. Modify the .ino file so both Flash and RAM usage increase, then verify stale detection.
	sketchV2 := `volatile uint8_t integrationPayload[64] = {1, 2, 3, 4};

void setup() {
  Serial.begin(9600);
  Serial.println("v2-integration-payload-growth-check");
  for (int i = 0; i < 64; i++) {
    integrationPayload[i] = (uint8_t)i;
  }
}

void loop() {
  Serial.println(integrationPayload[millis() & 63]);
  delay(500);
}
`
	if err := os.WriteFile(sketchFile, []byte(sketchV2), 0o600); err != nil {
		t.Fatalf("write sketch v2: %v", err)
	}

	staleRes, err := env.resolver.Resolve(ctx1, artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      integrationAVRFQBN,
	})
	if err != nil {
		t.Fatalf("Resolve after source edit failed: %v", err)
	}
	if staleRes.Freshness != artifacts.FreshnessStaleSourcesModified || !staleRes.Freshness.IsStale() {
		t.Fatalf("freshness after source edit = %q, want %q", staleRes.Freshness, artifacts.FreshnessStaleSourcesModified)
	}

	// Verify CrashDecode rejects the stale ELF with STALE_ELF before toolchain lookup.
	syntheticCrash := `Guru Meditation Error: Core  1 panic'ed (LoadProhibited). Exception was unhandled.
PC      : 0x400d1234  PS      : 0x00060030
Backtrace: 0x400d1234:0x3ffb1fb0 0x400d1260:0x3ffb1fd0
`
	_, crashErr := env.svc.CrashDecode(ctx1, service.CrashDecodeInput{
		SketchPath: sketchDir,
		BuildPath:  buildDir,
		FQBN:       integrationAVRFQBN,
		CrashLog:   syntheticCrash,
	})
	if !domain.IsCode(crashErr, domain.ErrStaleELF) {
		t.Fatalf("CrashDecode on stale ELF error = %v, want code %s", crashErr, domain.ErrStaleELF)
	}

	// 4. Recompile and verify freshness returns to fresh.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel2()
	compile2, err := env.svc.SketchCompile(ctx2, service.CompileInput{
		SketchPath:     sketchDir,
		BuildPath:      buildDir,
		FQBN:           integrationAVRFQBN,
		TimeoutSeconds: 120,
	})
	if err != nil {
		t.Fatalf("SketchCompile #2 failed: %v", err)
	}
	if !compile2.Success {
		t.Fatalf("SketchCompile #2 returned success=false: out=%s err=%s", compile2.CompilerOut, compile2.CompilerErr)
	}
	fresh2, err := env.resolver.Resolve(ctx2, artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      integrationAVRFQBN,
	})
	if err != nil {
		t.Fatalf("Resolve #2 failed: %v", err)
	}
	if fresh2.Freshness != artifacts.FreshnessFresh {
		t.Fatalf("freshness after build #2 = %q, want %q", fresh2.Freshness, artifacts.FreshnessFresh)
	}

	// 5. Verify MemoryReport returns populated positive build-to-build deltas.
	memOut, err := env.svc.MemoryReport(ctx2, service.MemoryReportInput{
		SketchPath: sketchDir,
		BuildPath:  buildDir,
	})
	if err != nil {
		t.Fatalf("MemoryReport failed: %v", err)
	}
	if memOut.Snapshot == nil {
		t.Fatalf("expected non-nil memory snapshot")
	}
	if memOut.Snapshot.Flash.DeltaBytes == nil {
		t.Fatalf("expected non-nil Flash delta_bytes comparing build #2 vs #1")
	}
	if memOut.Snapshot.RAM.DeltaBytes == nil {
		t.Fatalf("expected non-nil RAM delta_bytes comparing build #2 vs #1")
	}
	if *memOut.Snapshot.Flash.DeltaBytes <= 0 {
		t.Errorf("Flash delta_bytes = %d, want > 0 after growing sketch", *memOut.Snapshot.Flash.DeltaBytes)
	}
	if *memOut.Snapshot.RAM.DeltaBytes <= 0 {
		t.Errorf("RAM delta_bytes = %d, want > 0 after adding global payload buffer", *memOut.Snapshot.RAM.DeltaBytes)
	}
	t.Logf("memory delta: flash=%+d bytes (used=%d/%d), ram=%+d bytes (used=%d/%d)",
		*memOut.Snapshot.Flash.DeltaBytes, memOut.Snapshot.Flash.UsedBytes, memOut.Snapshot.Flash.MaxBytes,
		*memOut.Snapshot.RAM.DeltaBytes, memOut.Snapshot.RAM.UsedBytes, memOut.Snapshot.RAM.MaxBytes)
}

func findFunctionAddressInELF(elfPath, needle string) (uint64, string, error) {
	f, err := elf.Open(elfPath)
	if err != nil {
		return 0, "", fmt.Errorf("open ELF %q: %w", elfPath, err)
	}
	defer f.Close()

	syms, err := f.Symbols()
	if err != nil {
		return 0, "", fmt.Errorf("read symbols from %q: %w", elfPath, err)
	}
	for _, sym := range syms {
		if sym.Value == 0 || !strings.Contains(sym.Name, needle) {
			continue
		}
		if elf.ST_TYPE(sym.Info) == elf.STT_FUNC {
			return sym.Value, sym.Name, nil
		}
	}
	for _, sym := range syms {
		if sym.Value == 0 || !strings.Contains(sym.Name, needle) {
			continue
		}
		return sym.Value, sym.Name, nil
	}
	return 0, "", fmt.Errorf("symbol containing %q not found in %q", needle, elfPath)
}

func TestDoctorService_IntegrationESP32Addr2Line(t *testing.T) {
	env := newRealIntegrationEnv(t)

	listCtx, listCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer listCancel()
	coreOut, err := env.svc.CoreList(listCtx, service.CoreListInput{Refresh: true})
	if err != nil {
		t.Fatalf("CoreList failed: %v", err)
	}
	if !hasCore(coreOut.Cores, "esp32:esp32") {
		t.Skipf("esp32:esp32 core not installed locally; skipping real ESP32 addr2line symbolication integration test")
	}

	const markerFunc = "doctorIntegrationCrashMarker"
	sketchDir := filepath.Join(env.wsRoot, "ESP32CrashIntegration")
	buildDir := filepath.Join(env.wsRoot, "build-esp32")
	if err := os.MkdirAll(sketchDir, 0o755); err != nil {
		t.Fatalf("mkdir sketch dir: %v", err)
	}

	sketchCode := `volatile int markerSink = 0;

extern "C" __attribute__((noinline)) void doctorIntegrationCrashMarker() {
  markerSink++;
}

void setup() {
  doctorIntegrationCrashMarker();
}

void loop() {
  delay(1000);
}
`
	if err := os.WriteFile(filepath.Join(sketchDir, "ESP32CrashIntegration.ino"), []byte(sketchCode), 0o600); err != nil {
		t.Fatalf("write ESP32 sketch: %v", err)
	}

	compileCtx, compileCancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer compileCancel()
	compiled, err := env.svc.SketchCompile(compileCtx, service.CompileInput{
		SketchPath:     sketchDir,
		BuildPath:      buildDir,
		FQBN:           integrationESP32FQBN,
		TimeoutSeconds: 180,
	})
	if err != nil {
		t.Fatalf("ESP32 SketchCompile failed: %v", err)
	}
	if !compiled.Success {
		t.Fatalf("ESP32 SketchCompile returned success=false: out=%s err=%s", compiled.CompilerOut, compiled.CompilerErr)
	}
	if compiled.Manifest == nil {
		t.Fatalf("expected recorded ESP32 manifest (warnings=%v)", compiled.Warnings)
	}

	elfPath := filepath.Join(buildDir, filepath.FromSlash(compiled.Manifest.ELFRelPath))
	addr, symName, err := findFunctionAddressInELF(elfPath, markerFunc)
	if err != nil {
		t.Fatalf("locate %s in ELF: %v", markerFunc, err)
	}
	t.Logf("resolved ELF symbol %q at 0x%x", symName, addr)

	crashLog := fmt.Sprintf(`Guru Meditation Error: Core  1 panic'ed (LoadProhibited). Exception was unhandled.
Core  1 register dump:
PC      : 0x%08x  PS      : 0x00060030
Backtrace: 0x%08x:0x3ffb1fb0
`, addr, addr)

	decodeCtx, decodeCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer decodeCancel()
	decoded, err := env.svc.CrashDecode(decodeCtx, service.CrashDecodeInput{
		SketchPath:     sketchDir,
		BuildPath:      buildDir,
		FQBN:           integrationESP32FQBN,
		CrashLog:       crashLog,
		TimeoutSeconds: 30,
	})
	if err != nil {
		t.Fatalf("CrashDecode failed: %v", err)
	}
	if !decoded.Symbolicated {
		t.Fatalf("expected Symbolicated=true, got false (warnings=%v, hint=%q)", decoded.Warnings, decoded.Hint)
	}

	matched := false
	for _, fr := range decoded.Frames {
		if fr.Resolved && (strings.Contains(fr.Function, markerFunc) || strings.Contains(fr.File, "ESP32CrashIntegration.ino")) {
			matched = true
			t.Logf("decoded frame #%d: %s at %s:%d (addr=%s)", fr.Index, fr.Function, fr.File, fr.Line, fr.Address)
			break
		}
	}
	if !matched {
		t.Fatalf("expected at least one frame resolving to %q or ESP32CrashIntegration.ino, got frames: %+v", markerFunc, decoded.Frames)
	}
}
