package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

type fakeCLI struct {
	versionFn    func(ctx context.Context) (*arduino.VersionInfo, error)
	configDumpFn func(ctx context.Context) (*arduino.ConfigDumpResult, error)
	coreListFn   func(ctx context.Context) ([]arduino.InstalledCore, error)
	boardListFn  func(ctx context.Context) ([]arduino.DetectedPort, error)
	compileFn    func(ctx context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error)
	uploadFn     func(ctx context.Context, req arduino.UploadRequest) (*arduino.UploadResult, error)
}

func (f *fakeCLI) Version(ctx context.Context) (*arduino.VersionInfo, error) {
	if f.versionFn != nil {
		return f.versionFn(ctx)
	}
	return &arduino.VersionInfo{Application: "arduino-cli", VersionString: "1.1.1"}, nil
}
func (f *fakeCLI) ConfigDump(ctx context.Context) (*arduino.ConfigDumpResult, error) {
	if f.configDumpFn != nil {
		return f.configDumpFn(ctx)
	}
	return &arduino.ConfigDumpResult{DataDir: ""}, nil
}
func (f *fakeCLI) CoreList(ctx context.Context) ([]arduino.InstalledCore, error) {
	if f.coreListFn != nil {
		return f.coreListFn(ctx)
	}
	return []arduino.InstalledCore{}, nil
}
func (f *fakeCLI) BoardList(ctx context.Context) ([]arduino.DetectedPort, error) {
	if f.boardListFn != nil {
		return f.boardListFn(ctx)
	}
	return nil, nil
}
func (f *fakeCLI) Compile(ctx context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
	if f.compileFn != nil {
		return f.compileFn(ctx, req)
	}
	return &arduino.CompileResult{Success: true, FQBN: req.FQBN, SketchDir: req.SketchDir, BuildPath: req.BuildPath}, nil
}
func (f *fakeCLI) Upload(ctx context.Context, req arduino.UploadRequest) (*arduino.UploadResult, error) {
	if f.uploadFn != nil {
		return f.uploadFn(ctx, req)
	}
	return &arduino.UploadResult{Success: true, FQBN: req.FQBN, Port: req.Port}, nil
}

type fakeCrashDecoder struct {
	lastReq crash.DecodeRequest
	res     *crash.DecodeResult
	err     error
}

func (f *fakeCrashDecoder) Decode(_ context.Context, req crash.DecodeRequest) (*crash.DecodeResult, error) {
	f.lastReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.res != nil {
		return f.res, nil
	}
	return &crash.DecodeResult{Symbolicated: true}, nil
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.Now().Add(d)
	return ch
}

type pipeSerialPort struct {
	mu     sync.Mutex
	chunks [][]byte
	closed bool
	notify chan struct{}
}

func newPipeSerialPort(initial ...string) *pipeSerialPort {
	p := &pipeSerialPort{notify: make(chan struct{}, 16)}
	for _, s := range initial {
		p.chunks = append(p.chunks, []byte(s))
	}
	return p
}

func (p *pipeSerialPort) Read(buf []byte) (int, error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return 0, errors.New("port closed")
		}
		if len(p.chunks) > 0 {
			chunk := p.chunks[0]
			n := copy(buf, chunk)
			if n == len(chunk) {
				p.chunks = p.chunks[1:]
			} else {
				p.chunks[0] = chunk[n:]
			}
			p.mu.Unlock()
			return n, nil
		}
		p.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
}

func (p *pipeSerialPort) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return nil
}

type fakeSerialOpener struct {
	mu        sync.Mutex
	openCount int
	ports     map[string]*pipeSerialPort
	failOpen  error
	lastPorts []string
}

func newFakeSerialOpener() *fakeSerialOpener {
	return &fakeSerialOpener{ports: make(map[string]*pipeSerialPort)}
}

func (o *fakeSerialOpener) Open(_ context.Context, cfg serialmon.OpenConfig) (serialmon.SerialPort, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.openCount++
	o.lastPorts = append(o.lastPorts, cfg.Port)
	if o.failOpen != nil {
		return nil, o.failOpen
	}
	if existing, ok := o.ports[strings.ToUpper(cfg.Port)]; ok {
		return existing, nil
	}
	return newPipeSerialPort(), nil
}

type testHarness struct {
	ws        string
	extra     string
	sketchDir string
	cli       *fakeCLI
	crash     *fakeCrashDecoder
	opener    *fakeSerialOpener
	clock     *fakeClock
	svc       *DoctorService
}

func newTestHarness(t *testing.T) *testHarness {
	t.Helper()
	ws := t.TempDir()
	extra := t.TempDir()
	sketchDir := filepath.Join(ws, "blink")
	if err := os.MkdirAll(sketchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sketchDir, "blink.ino"), []byte("void setup(){}\nvoid loop(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsGuard, err := fsguard.NewWorkspaceGuard(ws)
	if err != nil {
		t.Fatal(err)
	}
	extraGuard, err := fsguard.NewReadOnlyRootGuard(extra)
	if err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{now: time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)}
	cli := &fakeCLI{}
	dec := &fakeCrashDecoder{}
	opener := newFakeSerialOpener()
	serial := serialmon.NewPortCoordinator(
		opener,
		serialmon.WithClock(clk),
		serialmon.WithReleaseGrace(0),
		serialmon.WithPostResetSettle(0),
		serialmon.WithResumeBackoff([]time.Duration{0}),
	)
	mem, err := memreport.NewReporter(wsGuard, []*fsguard.ReadOnlyRootGuard{extraGuard}, clk, memreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	art := artifacts.NewResolver(wsGuard, []*fsguard.ReadOnlyRootGuard{extraGuard}, clk)
	svc, err := NewDoctorService(Deps{
		CLI:                cli,
		Artifacts:          art,
		Crash:              dec,
		Serial:             serial,
		Memory:             mem,
		Workspace:          wsGuard,
		ExtraRoots:         []*fsguard.ReadOnlyRootGuard{extraGuard},
		Clock:              clk,
		CLIBinary:          "arduino-cli",
		CLIDiscoverySource: "path",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.CloseAll(context.Background()) })
	return &testHarness{
		ws:        ws,
		extra:     extra,
		sketchDir: sketchDir,
		cli:       cli,
		crash:     dec,
		opener:    opener,
		clock:     clk,
		svc:       svc,
	}
}

func validPort() string {
	if os.PathSeparator == '\\' {
		return "COM5"
	}
	return "/dev/ttyUSB0"
}

func altPort() string {
	if os.PathSeparator == '\\' {
		return "COM6"
	}
	return "/dev/ttyACM0"
}

func TestDoctorEnvironmentCheck(t *testing.T) {
	h := newTestHarness(t)
	dataDir := t.TempDir()
	h.cli.configDumpFn = func(context.Context) (*arduino.ConfigDumpResult, error) {
		return &arduino.ConfigDumpResult{DataDir: dataDir}, nil
	}
	h.cli.coreListFn = func(context.Context) ([]arduino.InstalledCore, error) {
		return []arduino.InstalledCore{
			{ID: "arduino:avr", Name: "Arduino AVR Boards", InstalledVersion: "1.8.6"},
		}, nil
	}

	out, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil {
		t.Fatalf("DoctorEnvironmentCheck() error = %v", err)
	}
	if !out.OK {
		t.Fatalf("expected OK=true, issues=%v", out.Issues)
	}
	if out.CLIVersion != "1.1.1" {
		t.Errorf("CLIVersion = %q, want 1.1.1", out.CLIVersion)
	}
	if out.CLIDiscoverySource != "path" {
		t.Errorf("CLIDiscoverySource = %q, want path", out.CLIDiscoverySource)
	}
	if out.DataDir != dataDir {
		t.Errorf("DataDir = %q, want %q", out.DataDir, dataDir)
	}
	if len(out.InstalledCores) != 1 || out.InstalledCores[0].ID != "arduino:avr" {
		t.Errorf("InstalledCores = %+v, want [arduino:avr]", out.InstalledCores)
	}
	if len(out.ExtraBuildRoots) != 1 {
		t.Errorf("len(ExtraBuildRoots) = %d, want 1", len(out.ExtraBuildRoots))
	}
	if len(out.ToolchainProbes) == 0 {
		t.Errorf("expected non-empty ToolchainProbes")
	}
	for _, probe := range out.ToolchainProbes {
		if probe.Status != "not_installed" {
			t.Errorf("probe %s Status = %q, want not_installed", probe.Arch, probe.Status)
		}
		if probe.Error != "" {
			t.Errorf("probe %s Error = %q, want empty for not_installed", probe.Arch, probe.Error)
		}
		if probe.Hint == "" {
			t.Errorf("probe %s Hint = empty, want actionable hint", probe.Arch)
		}
	}

	// CoreList error marks OK=false with issue recorded.
	h.cli.coreListFn = func(context.Context) ([]arduino.InstalledCore, error) {
		return nil, domain.NewError(domain.ErrInternal, "core list exploded", "")
	}
	outCoreErr, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil {
		t.Fatalf("DoctorEnvironmentCheck(core list error) unexpected error = %v", err)
	}
	if outCoreErr.OK || len(outCoreErr.Issues) == 0 || !strings.Contains(outCoreErr.Issues[0], "core list") {
		t.Fatalf("expected OK=false and core list issue, got %+v", outCoreErr)
	}
	h.cli.coreListFn = nil

	// Version error marks OK=false with issue recorded.
	h.cli.versionFn = func(context.Context) (*arduino.VersionInfo, error) {
		return nil, domain.NewError(domain.ErrCLINotFound, "arduino-cli missing", "Install arduino-cli.")
	}
	out2, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil {
		t.Fatalf("DoctorEnvironmentCheck(missing cli) unexpected error = %v", err)
	}
	if out2.OK || len(out2.Issues) == 0 {
		t.Fatalf("expected OK=false and issues when CLI missing, got %+v", out2)
	}

	t.Run("toolchain probe classification", func(t *testing.T) {
		foundProbe := classifyToolchainProbe(domain.ArchESP32Xtensa, &crash.ToolchainResolution{
			Addr2LinePath: "/tools/xtensa-esp32-elf-addr2line",
			Source:        "packages",
			Version:       "12.2.0",
		}, nil)
		if !foundProbe.Found || foundProbe.Status != "found" || foundProbe.Addr2LinePath == "" {
			t.Errorf("unexpected foundProbe: %+v", foundProbe)
		}

		missingProbe := classifyToolchainProbe(domain.ArchESP32RISCV, nil, domain.NewError(domain.ErrToolchainNotFound, "not found", "Install esp32 core."))
		if missingProbe.Found || missingProbe.Status != "not_installed" || missingProbe.Error != "" || missingProbe.Hint != "Install esp32 core." {
			t.Errorf("unexpected missingProbe: %+v", missingProbe)
		}

		missingFallbackProbe := classifyToolchainProbe(domain.ArchESP32RISCV, nil, domain.NewError(domain.ErrToolchainNotFound, "not found", ""))
		if missingFallbackProbe.Status != "not_installed" || missingFallbackProbe.Hint == "" {
			t.Errorf("unexpected missingFallbackProbe: %+v", missingFallbackProbe)
		}

		errProbe := classifyToolchainProbe(domain.ArchESP8266Xtensa, nil, domain.NewError(domain.ErrInternal, "permission denied", "Check permissions."))
		if errProbe.Found || errProbe.Status != "error" || !strings.Contains(errProbe.Error, "permission denied") || errProbe.Hint != "Check permissions." {
			t.Errorf("unexpected errProbe: %+v", errProbe)
		}
	})
}

func TestBoardList_EnrichesActiveSessions(t *testing.T) {
	h := newTestHarness(t)
	p1 := validPort()
	p2 := altPort()

	if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p1}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p2, BaudRate: 9600}); err != nil {
		t.Fatal(err)
	}

	detectedAddr := p1
	if runtime.GOOS == "windows" {
		detectedAddr = strings.ToLower(p1)
	}
	h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
		return []arduino.DetectedPort{
			{Address: detectedAddr, Label: p1, Protocol: "serial"},
		}, nil
	}

	out, err := h.svc.BoardList(context.Background(), BoardListInput{})
	if err != nil {
		t.Fatalf("BoardList() error = %v", err)
	}
	if len(out.Ports) != 2 {
		t.Fatalf("len(Ports) = %d, want 2 (1 detected + 1 active-only)", len(out.Ports))
	}
	if out.Ports[0].MonitorState != domain.PortStateMonitoring || !out.Ports[0].Detected {
		t.Errorf("port 0 = %+v, want detected & monitoring", out.Ports[0])
	}
	if out.Ports[1].Detected || out.Ports[1].MonitorState != domain.PortStateMonitoring || out.Ports[1].MonitorBaudRate != 9600 {
		t.Errorf("port 1 = %+v, want active-only monitoring at 9600", out.Ports[1])
	}
}

func TestSketchCompile_AndMemoryReport(t *testing.T) {
	h := newTestHarness(t)
	h.cli.compileFn = func(_ context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
		if err := os.MkdirAll(req.BuildPath, 0o755); err != nil {
			return nil, err
		}
		// Write a minimal valid ELF file so Artifacts.RecordManifest succeeds.
		elf := filepath.Join(req.BuildPath, "blink.ino.elf")
		if err := os.WriteFile(elf, append([]byte{0x7f, 'E', 'L', 'F'}, make([]byte, 32)...), 0o644); err != nil {
			return nil, err
		}
		return &arduino.CompileResult{
			Success:   true,
			FQBN:      req.FQBN,
			SketchDir: req.SketchDir,
			BuildPath: req.BuildPath,
			Sections: []arduino.SectionSize{
				{Name: "text", Size: 100000, MaxSize: 1000000},
				{Name: "data", Size: 10000, MaxSize: 100000},
			},
		}, nil
	}

	// Workspace escape on BuildPath fails before CLI invocation.
	if _, err := h.svc.SketchCompile(context.Background(), CompileInput{
		SketchPath: h.sketchDir,
		FQBN:       "esp32:esp32:esp32",
		BuildPath:  filepath.Join(h.extra, "nope"),
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("expected WORKSPACE_ESCAPE, got %v", err)
	}

	// Negative timeout rejected.
	if _, err := h.svc.SketchCompile(context.Background(), CompileInput{
		SketchPath:     h.sketchDir,
		FQBN:           "esp32:esp32:esp32",
		TimeoutSeconds: -1,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("expected VALIDATION_ERROR for negative timeout, got %v", err)
	}

	out, err := h.svc.SketchCompile(context.Background(), CompileInput{
		SketchPath: h.sketchDir,
		FQBN:       "esp32:esp32:esp32",
	})
	if err != nil {
		t.Fatalf("SketchCompile() error = %v", err)
	}
	if !out.Success || out.Manifest == nil || out.Memory == nil {
		t.Fatalf("expected manifest and memory snapshot, got %+v", out)
	}
	if out.Memory.Flash.UsedBytes != 100000 || out.Memory.RAM.UsedBytes != 10000 {
		t.Fatalf("unexpected memory usage: %+v", out.Memory)
	}

	// Cached memory_report reads snapshot using SketchPath default build path.
	cached, err := h.svc.MemoryReport(context.Background(), MemoryReportInput{
		SketchPath: h.sketchDir,
	})
	if err != nil {
		t.Fatalf("MemoryReport(cached) error = %v", err)
	}
	if cached.Compiled || cached.Snapshot.Flash.UsedBytes != 100000 {
		t.Fatalf("unexpected cached report: %+v", cached)
	}

	// memory_report with compile=true recompiles and computes delta.
	rebuilt, err := h.svc.MemoryReport(context.Background(), MemoryReportInput{
		SketchPath: h.sketchDir,
		FQBN:       "esp32:esp32:esp32",
		Compile:    true,
	})
	if err != nil {
		t.Fatalf("MemoryReport(compile=true) error = %v", err)
	}
	if !rebuilt.Compiled || rebuilt.Snapshot.Flash.DeltaBytes == nil || *rebuilt.Snapshot.Flash.DeltaBytes != 0 {
		t.Fatalf("expected compiled=true and delta=0, got %+v", rebuilt)
	}
}

func TestSketchUpload_CoordinatesAndResumesOnUpdatedPort(t *testing.T) {
	h := newTestHarness(t)
	p1 := validPort()
	p2 := altPort()

	// Start monitor on p1 before upload.
	if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p1}); err != nil {
		t.Fatal(err)
	}

	// Create managed default build dir to verify auto InputDir selection.
	wsGuard, _ := fsguard.NewWorkspaceGuard(h.ws)
	defBuild, err := fsguard.DefaultBuildPath(wsGuard, h.sketchDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(defBuild, 0o755); err != nil {
		t.Fatal(err)
	}

	var gotInputDir string
	h.cli.uploadFn = func(_ context.Context, req arduino.UploadRequest) (*arduino.UploadResult, error) {
		gotInputDir = req.InputDir
		return &arduino.UploadResult{
			Success:           true,
			FQBN:              req.FQBN,
			Port:              req.Port,
			UpdatedUploadPort: p2,
		}, nil
	}

	out, err := h.svc.SketchUpload(context.Background(), UploadInput{
		SketchPath: h.sketchDir,
		FQBN:       "esp32:esp32:esp32s3",
		Port:       p1,
	})
	if err != nil {
		t.Fatalf("SketchUpload() error = %v", err)
	}
	if gotInputDir == "" {
		t.Errorf("expected managed default build dir passed as InputDir")
	}
	if !out.WasMonitoring || !out.Resumed || out.ResumedPort != p2 {
		t.Fatalf("unexpected upload resume output: %+v", out)
	}
}

func TestSerialMonitorAndDiagnose_BoundsAndIdempotency(t *testing.T) {
	h := newTestHarness(t)
	p := validPort()

	if _, err := h.svc.SerialMonitorRead(context.Background(), SerialReadInput{Port: p, Limit: -5}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("expected VALIDATION_ERROR for negative limit, got %v", err)
	}

	// Idempotent stop on closed port.
	st, err := h.svc.SerialMonitorStop(context.Background(), SerialStopInput{Port: p})
	if err != nil || st.State != domain.PortStateClosed {
		t.Fatalf("expected idempotent closed stop, got st=%+v err=%v", st, err)
	}

	diag, err := h.svc.SerialDiagnose(context.Background(), SerialDiagnoseInput{Port: p})
	if err != nil || diag.State != domain.PortStateClosed {
		t.Fatalf("unexpected diagnose result: %+v err=%v", diag, err)
	}
}

func TestCrashDecode_RawAndSerialBuffer(t *testing.T) {
	h := newTestHarness(t)
	p := validPort()

	// Raw crash log path.
	out, err := h.svc.CrashDecode(context.Background(), CrashDecodeInput{
		SketchPath:    h.sketchDir,
		CrashLog:      "Guru Meditation Error: Core 0 panic'ed",
		AllowStaleELF: true,
	})
	if err != nil {
		t.Fatalf("CrashDecode(raw) error = %v", err)
	}
	if out.Source != "raw" || !h.crash.lastReq.AllowStaleELF {
		t.Fatalf("unexpected raw decode output: %+v req=%+v", out, h.crash.lastReq)
	}

	// Missing both crash_log and port -> ErrValidation.
	if _, err := h.svc.CrashDecode(context.Background(), CrashDecodeInput{
		SketchPath: h.sketchDir,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("expected VALIDATION_ERROR when missing crash_log and port, got %v", err)
	}

	// Empty serial buffer -> ErrCrashNotDetected.
	if _, err := h.svc.CrashDecode(context.Background(), CrashDecodeInput{
		SketchPath: h.sketchDir,
		Port:       p,
	}); !domain.IsCode(err, domain.ErrCrashNotDetected) {
		t.Fatalf("expected CRASH_NOT_DETECTED on empty buffer, got %v", err)
	}

	// Populated serial buffer -> Source == "serial_buffer".
	h.opener.ports[strings.ToUpper(p)] = newPipeSerialPort("Backtrace: 0x400d1234:0x3ffb0000\n")
	if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		read, _ := h.svc.SerialMonitorRead(context.Background(), SerialReadInput{Port: p})
		if len(read.Entries) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	out2, err := h.svc.CrashDecode(context.Background(), CrashDecodeInput{
		SketchPath: h.sketchDir,
		Port:       p,
	})
	if err != nil {
		t.Fatalf("CrashDecode(serial_buffer) error = %v", err)
	}
	if out2.Source != "serial_buffer" || !strings.Contains(h.crash.lastReq.CrashLog, "0x400d1234") {
		t.Fatalf("unexpected serial_buffer decode: out=%+v req=%+v", out2, h.crash.lastReq)
	}

	// Oversized chip_hint (> 64 chars) rejected.
	if _, err := h.svc.CrashDecode(context.Background(), CrashDecodeInput{
		SketchPath: h.sketchDir,
		CrashLog:   "Guru Meditation Error",
		ChipHint:   strings.Repeat("a", 65),
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("oversized chip_hint err = %v, want VALIDATION_ERROR", err)
	}
}

func TestSketchCompile_ShortCircuitAndBuildPathSafety(t *testing.T) {
	h := newTestHarness(t)

	// build_path == sketch_path and .git rejected before CLI invocation.
	cliCalled := false
	h.cli.compileFn = func(_ context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
		cliCalled = true
		return &arduino.CompileResult{
			Success:   false,
			FQBN:      req.FQBN,
			SketchDir: req.SketchDir,
			BuildPath: req.BuildPath,
		}, nil
	}
	if _, err := h.svc.SketchCompile(context.Background(), CompileInput{
		SketchPath: h.sketchDir,
		BuildPath:  h.sketchDir,
		FQBN:       "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("build_path == sketch_path err = %v, want VALIDATION_ERROR", err)
	}
	if _, err := h.svc.SketchCompile(context.Background(), CompileInput{
		SketchPath: h.sketchDir,
		BuildPath:  filepath.Join(h.ws, ".git", "out"),
		FQBN:       "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("build_path in .git err = %v, want VALIDATION_ERROR", err)
	}
	if cliCalled {
		t.Fatalf("CLI Compile must not be invoked when build_path safety check fails")
	}

	// !res.Success short-circuits before RecordManifest and ComputeAndPersist.
	out, err := h.svc.SketchCompile(context.Background(), CompileInput{
		SketchPath: h.sketchDir,
		FQBN:       "esp32:esp32:esp32",
	})
	if err != nil {
		t.Fatalf("unexpected error on !Success result: %v", err)
	}
	if out.Success || out.Manifest != nil || out.Memory != nil || len(out.Warnings) != 0 {
		t.Fatalf("expected short-circuit without manifest/memory/warnings, got %+v", out)
	}
}

func TestCrashDecode_UsesReadLatestWindow(t *testing.T) {
	h := newTestHarness(t)
	p := validPort()

	var sb strings.Builder
	for i := 1; i <= maxSerialReadLimit+10; i++ {
		if i == maxSerialReadLimit+10 {
			sb.WriteString("LATEST_CRASH_MARKER Backtrace: 0x400d9999:0x3ffb0000\n")
		} else {
			sb.WriteString("old noise line\n")
		}
	}
	h.opener.ports[strings.ToUpper(p)] = newPipeSerialPort(sb.String())
	if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		latest, _ := h.svc.SerialMonitorRead(context.Background(), SerialReadInput{Port: p, Limit: 1})
		if latest.NextCursor >= uint64(maxSerialReadLimit+10) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	out, err := h.svc.CrashDecode(context.Background(), CrashDecodeInput{
		SketchPath: h.sketchDir,
		Port:       p,
	})
	if err != nil {
		t.Fatalf("CrashDecode(serial_buffer large) error = %v", err)
	}
	if out.Source != "serial_buffer" || !strings.Contains(h.crash.lastReq.CrashLog, "LATEST_CRASH_MARKER") {
		t.Fatalf("expected ReadLatest to include newest marker, got len=%d", len(h.crash.lastReq.CrashLog))
	}
}
