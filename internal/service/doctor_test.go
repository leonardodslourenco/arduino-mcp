package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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
	versionFn      func(ctx context.Context) (*arduino.VersionInfo, error)
	configDumpFn   func(ctx context.Context) (*arduino.ConfigDumpResult, error)
	coreListFn     func(ctx context.Context) ([]arduino.InstalledCore, error)
	coreInstallFn  func(ctx context.Context, req arduino.CoreInstallRequest) (*arduino.CoreInstallResult, error)
	boardListFn    func(ctx context.Context) ([]arduino.DetectedPort, error)
	boardListAllFn func(ctx context.Context, req arduino.BoardListAllRequest) ([]arduino.BoardSummary, error)
	boardDetailsFn func(ctx context.Context, fqbn string) (*arduino.BoardDetails, error)
	libListFn      func(ctx context.Context, req arduino.LibListRequest) ([]arduino.InstalledLibrary, error)
	libSearchFn    func(ctx context.Context, req arduino.LibSearchRequest) (*arduino.LibSearchResult, error)
	libInstallFn   func(ctx context.Context, req arduino.LibInstallRequest) (*arduino.LibInstallResult, error)
	compileFn      func(ctx context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error)
	uploadFn       func(ctx context.Context, req arduino.UploadRequest) (*arduino.UploadResult, error)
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
func (f *fakeCLI) CoreInstall(ctx context.Context, req arduino.CoreInstallRequest) (*arduino.CoreInstallResult, error) {
	if f.coreInstallFn != nil {
		return f.coreInstallFn(ctx, req)
	}
	return &arduino.CoreInstallResult{CoreSpec: req.CoreSpec, UpdatedIndex: req.UpdateIndex}, nil
}
func (f *fakeCLI) BoardList(ctx context.Context) ([]arduino.DetectedPort, error) {
	if f.boardListFn != nil {
		return f.boardListFn(ctx)
	}
	return nil, nil
}
func (f *fakeCLI) BoardListAll(ctx context.Context, req arduino.BoardListAllRequest) ([]arduino.BoardSummary, error) {
	if f.boardListAllFn != nil {
		return f.boardListAllFn(ctx, req)
	}
	return []arduino.BoardSummary{}, nil
}
func (f *fakeCLI) BoardDetails(ctx context.Context, fqbn string) (*arduino.BoardDetails, error) {
	if f.boardDetailsFn != nil {
		return f.boardDetailsFn(ctx, fqbn)
	}
	return &arduino.BoardDetails{FQBN: fqbn}, nil
}
func (f *fakeCLI) LibList(ctx context.Context, req arduino.LibListRequest) ([]arduino.InstalledLibrary, error) {
	if f.libListFn != nil {
		return f.libListFn(ctx, req)
	}
	return []arduino.InstalledLibrary{}, nil
}
func (f *fakeCLI) LibSearch(ctx context.Context, req arduino.LibSearchRequest) (*arduino.LibSearchResult, error) {
	if f.libSearchFn != nil {
		return f.libSearchFn(ctx, req)
	}
	return &arduino.LibSearchResult{Query: req.Query, Libraries: []arduino.LibrarySearchHit{}}, nil
}
func (f *fakeCLI) LibInstall(ctx context.Context, req arduino.LibInstallRequest) (*arduino.LibInstallResult, error) {
	if f.libInstallFn != nil {
		return f.libInstallFn(ctx, req)
	}
	return &arduino.LibInstallResult{LibrarySpec: req.LibrarySpec, UpdatedIndex: req.UpdateIndex, NoDeps: req.NoDeps}, nil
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
	mu      sync.Mutex
	lastReq crash.DecodeRequest
	res     *crash.DecodeResult
	err     error
}

func (f *fakeCrashDecoder) Decode(_ context.Context, req crash.DecodeRequest) (*crash.DecodeResult, error) {
	f.mu.Lock()
	f.lastReq = req
	err := f.err
	var res *crash.DecodeResult
	if f.res != nil {
		res = cloneCrashDecodeOutput(&CrashDecodeOutput{DecodeResult: f.res}).DecodeResult
	}
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if res != nil {
		return res, nil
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
	mu      sync.Mutex
	chunks  [][]byte
	written []byte
	dtrLog  []bool
	rtsLog  []bool
	closed  bool
	notify  chan struct{}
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

func (p *pipeSerialPort) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, errors.New("port closed")
	}
	p.written = append(p.written, data...)
	return len(data), nil
}

func (p *pipeSerialPort) SetDTR(dtr bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("port closed")
	}
	p.dtrLog = append(p.dtrLog, dtr)
	return nil
}

func (p *pipeSerialPort) SetRTS(rts bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("port closed")
	}
	p.rtsLog = append(p.rtsLog, rts)
	return nil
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
	outCoreErr, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{Refresh: true})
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
	out2, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{Refresh: true})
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

func TestSketchCompile_TokenEfficiency(t *testing.T) {
	h := newTestHarness(t)
	if err := os.WriteFile(filepath.Join(h.sketchDir, "helper.h"), []byte("#pragma once\nint foo();\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const rawCompilerOut = "Sketch uses 250000 bytes (19%) of program storage space. Maximum is 1310720 bytes.\nGlobal variables use 21000 bytes (6%) of dynamic memory, leaving 306680 bytes for local variables. Maximum is 327680 bytes.\n"
	const rawCompilerErr = "warning: unused variable 'x'\n"

	compileSuccess := true
	h.cli.compileFn = func(_ context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
		if err := os.MkdirAll(req.BuildPath, 0o755); err != nil {
			return nil, err
		}
		if compileSuccess {
			elf := filepath.Join(req.BuildPath, "blink.ino.elf")
			if err := os.WriteFile(elf, append([]byte{0x7f, 'E', 'L', 'F'}, make([]byte, 32)...), 0o644); err != nil {
				return nil, err
			}
		}
		// Leave Sections empty so memory report MUST parse rawCompilerOut via regex fallback.
		return &arduino.CompileResult{
			Success:     compileSuccess,
			FQBN:        req.FQBN,
			SketchDir:   req.SketchDir,
			BuildPath:   req.BuildPath,
			CompilerOut: rawCompilerOut,
			CompilerErr: rawCompilerErr,
		}, nil
	}

	// 1. Compact default (Verbose: false) on success.
	compact, err := h.svc.SketchCompile(context.Background(), CompileInput{
		SketchPath: h.sketchDir,
		FQBN:       "esp32:esp32:esp32",
	})
	if err != nil {
		t.Fatalf("SketchCompile(compact) error = %v", err)
	}
	if !compact.Success || compact.Manifest == nil || compact.Memory == nil {
		t.Fatalf("unexpected compact output: %+v", compact)
	}
	if compact.Manifest.SourceCount != 2 || len(compact.Manifest.Sources) != 0 {
		t.Fatalf("compact manifest source_count=%d sources=%v, want 2 / empty", compact.Manifest.SourceCount, compact.Manifest.Sources)
	}
	if compact.CompilerOut != "" {
		t.Fatalf("expected empty CompilerOut on compact success, got %q", compact.CompilerOut)
	}
	if compact.CompilerErr != rawCompilerErr {
		t.Fatalf("CompilerErr = %q, want %q", compact.CompilerErr, rawCompilerErr)
	}
	if compact.Memory.Flash.UsedBytes != 250000 || compact.Memory.RAM.UsedBytes != 21000 {
		t.Fatalf("expected memory parsed via regex fallback from full CompilerOut, got %+v", compact.Memory)
	}

	rawJSON, err := json.Marshal(compact)
	if err != nil {
		t.Fatalf("json.Marshal(compact): %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(compact): %v", err)
	}
	if _, exists := decoded["compiler_out"]; exists {
		t.Fatalf("compact JSON must omit compiler_out, got %s", rawJSON)
	}
	manifestMap, ok := decoded["manifest"].(map[string]any)
	if !ok {
		t.Fatalf("expected manifest object in compact JSON, got %s", rawJSON)
	}
	if _, exists := manifestMap["sources"]; exists {
		t.Fatalf("compact manifest JSON must omit sources, got %s", rawJSON)
	}
	if sc, ok := manifestMap["source_count"].(float64); !ok || int(sc) != 2 {
		t.Fatalf("compact manifest source_count = %v, want 2", manifestMap["source_count"])
	}

	// Verify full manifest on disk still contains all sources with SHA-256 hashes.
	diskBytes, err := os.ReadFile(filepath.Join(compact.BuildPath, artifacts.ManifestFilename))
	if err != nil {
		t.Fatalf("ReadFile(disk manifest): %v", err)
	}
	var diskManifest artifacts.BuildManifest
	if err := json.Unmarshal(diskBytes, &diskManifest); err != nil {
		t.Fatalf("Unmarshal(disk manifest): %v", err)
	}
	if len(diskManifest.Sources) != 2 {
		t.Fatalf("disk manifest sources len = %d, want 2", len(diskManifest.Sources))
	}
	for _, src := range diskManifest.Sources {
		if len(src.SHA256) != 64 {
			t.Errorf("disk manifest source %q has invalid SHA256 %q", src.RelPath, src.SHA256)
		}
	}

	// 2. Verbose: true includes both manifest.sources and compiler_out.
	verbose, err := h.svc.SketchCompile(context.Background(), CompileInput{
		SketchPath: h.sketchDir,
		FQBN:       "esp32:esp32:esp32",
		Verbose:    true,
	})
	if err != nil {
		t.Fatalf("SketchCompile(verbose) error = %v", err)
	}
	if verbose.CompilerOut != rawCompilerOut {
		t.Fatalf("verbose CompilerOut = %q, want %q", verbose.CompilerOut, rawCompilerOut)
	}
	if verbose.Manifest == nil || verbose.Manifest.SourceCount != 2 || len(verbose.Manifest.Sources) != 2 {
		t.Fatalf("verbose manifest = %+v, want source_count=2 and 2 sources", verbose.Manifest)
	}

	// 3. Failure (Success: false) preserves full compiler_out and compiler_err even when Verbose: false.
	compileSuccess = false
	failed, err := h.svc.SketchCompile(context.Background(), CompileInput{
		SketchPath: h.sketchDir,
		FQBN:       "esp32:esp32:esp32",
		Verbose:    false,
	})
	if err != nil {
		t.Fatalf("SketchCompile(failed) unexpected error = %v", err)
	}
	if failed.Success {
		t.Fatal("expected Success=false")
	}
	if failed.CompilerOut != rawCompilerOut || failed.CompilerErr != rawCompilerErr {
		t.Fatalf("failed compile must preserve compiler_out and compiler_err, got out=%q err=%q", failed.CompilerOut, failed.CompilerErr)
	}
}

func TestDoctorEnvironmentCheck_MetadataCacheAndRefresh(t *testing.T) {
	h := newTestHarness(t)
	dataDir := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	xtensaBin := filepath.Join(dataDir, "packages", "esp32", "tools", "esp-x32", "2411", "bin", "xtensa-esp-elf-addr2line"+ext)
	if err := os.MkdirAll(filepath.Dir(xtensaBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(xtensaBin, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}

	var (
		mu         sync.Mutex
		verCalls   int
		cfgCalls   int
		coreCalls  int
		curVer     = "1.1.1"
		curCoreID  = "esp32:esp32"
		failVer    error
		failCore   error
		failConfig error
	)
	h.cli.versionFn = func(context.Context) (*arduino.VersionInfo, error) {
		mu.Lock()
		defer mu.Unlock()
		verCalls++
		if failVer != nil {
			return nil, failVer
		}
		return &arduino.VersionInfo{Application: "arduino-cli", VersionString: curVer}, nil
	}
	h.cli.configDumpFn = func(context.Context) (*arduino.ConfigDumpResult, error) {
		mu.Lock()
		defer mu.Unlock()
		cfgCalls++
		if failConfig != nil {
			return nil, failConfig
		}
		return &arduino.ConfigDumpResult{DataDir: dataDir}, nil
	}
	h.cli.coreListFn = func(context.Context) ([]arduino.InstalledCore, error) {
		mu.Lock()
		defer mu.Unlock()
		coreCalls++
		if failCore != nil {
			return nil, failCore
		}
		return []arduino.InstalledCore{{ID: curCoreID, InstalledVersion: "3.1.0"}}, nil
	}

	// 1. Initial errors are NOT cached.
	failVer = errors.New("boom version")
	failCore = errors.New("boom cores")
	failConfig = errors.New("boom config")
	outErr, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil || outErr.OK || len(outErr.Issues) != 3 {
		t.Fatalf("expected 3 issues on initial error, got out=%+v err=%v", outErr, err)
	}

	failVer, failCore, failConfig = nil, nil, nil
	out1, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil || !out1.OK {
		t.Fatalf("expected retry to succeed (errors must not be cached), got out=%+v err=%v", out1, err)
	}
	if verCalls != 2 || cfgCalls != 2 || coreCalls != 2 {
		t.Fatalf("calls after retry = (%d,%d,%d), want (2,2,2)", verCalls, cfgCalls, coreCalls)
	}
	if out1.ToolchainProbes[0].Status != "found" || out1.ToolchainProbes[1].Status != "not_installed" {
		t.Fatalf("unexpected toolchain probes: %+v", out1.ToolchainProbes)
	}

	// Mutate returned slice — must NOT corrupt cached copy.
	out1.InstalledCores[0].ID = "MUTATED"

	// 2. Cache hit within TTL (advance clock by 15s < 30s default TTL).
	h.clock.mu.Lock()
	h.clock.now = h.clock.now.Add(15 * time.Second)
	h.clock.mu.Unlock()
	curVer = "9.9.9"
	curCoreID = "changed:core"

	out2, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil || !out2.OK {
		t.Fatalf("cache hit call failed: out=%+v err=%v", out2, err)
	}
	if verCalls != 2 || cfgCalls != 2 || coreCalls != 2 {
		t.Fatalf("expected cache hit (2,2,2), got (%d,%d,%d)", verCalls, cfgCalls, coreCalls)
	}
	if out2.CLIVersion != "1.1.1" {
		t.Fatalf("cached CLIVersion = %q, want 1.1.1", out2.CLIVersion)
	}
	if len(out2.InstalledCores) != 1 || out2.InstalledCores[0].ID != "esp32:esp32" {
		t.Fatalf("cached InstalledCores corrupted by caller mutation: %+v", out2.InstalledCores)
	}

	// 3. Failed Refresh: true reports error without overwriting unexpired cached entry.
	failVer = errors.New("refresh failed")
	outRefreshFail, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{Refresh: true})
	if err != nil || outRefreshFail.OK || len(outRefreshFail.Issues) != 1 {
		t.Fatalf("expected 1 issue on failed refresh, got out=%+v err=%v", outRefreshFail, err)
	}
	failVer = nil
	outAfterFail, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil || !outAfterFail.OK || outAfterFail.CLIVersion != "1.1.1" {
		t.Fatalf("expected unexpired cache preserved after failed refresh, got %+v err=%v", outAfterFail, err)
	}

	// 4. Successful Refresh: true bypasses cache and updates it.
	curVer = "1.2.0"
	curCoreID = "esp8266:esp8266"
	outRefreshed, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{Refresh: true})
	if err != nil || !outRefreshed.OK {
		t.Fatalf("Refresh call failed: out=%+v err=%v", outRefreshed, err)
	}
	if outRefreshed.CLIVersion != "1.2.0" || outRefreshed.InstalledCores[0].ID != "esp8266:esp8266" {
		t.Fatalf("unexpected refreshed metadata: %+v", outRefreshed)
	}

	// 5. TTL expiry re-queries CLI.
	h.clock.mu.Lock()
	h.clock.now = h.clock.now.Add(31 * time.Second)
	h.clock.mu.Unlock()
	curVer = "1.3.0"
	mu.Lock()
	beforeVer, beforeCfg, beforeCore := verCalls, cfgCalls, coreCalls
	mu.Unlock()
	outExpired, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil || !outExpired.OK {
		t.Fatalf("post-expiry call failed: out=%+v err=%v", outExpired, err)
	}
	if outExpired.CLIVersion != "1.3.0" {
		t.Fatalf("expected post-expiry CLIVersion=1.3.0, got %q", outExpired.CLIVersion)
	}
	if verCalls != beforeVer+1 || cfgCalls != beforeCfg+1 || coreCalls != beforeCore+1 {
		t.Fatalf("expected +1 call after expiry, got (%d,%d,%d) vs (%d,%d,%d)", verCalls, cfgCalls, coreCalls, beforeVer, beforeCfg, beforeCore)
	}

	// 6. Concurrent calls are race-free.
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		refresh := i%4 == 0
		go func() {
			defer wg.Done()
			if _, callErr := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{Refresh: refresh}); callErr != nil {
				t.Errorf("concurrent DoctorEnvironmentCheck failed: %v", callErr)
			}
		}()
	}
	wg.Wait()

	// 7. Negative MetadataCacheTTL disables caching.
	wsGuard, _ := fsguard.NewWorkspaceGuard(h.ws)
	extraGuard, _ := fsguard.NewReadOnlyRootGuard(h.extra)
	serial := serialmon.NewPortCoordinator(h.opener, serialmon.WithClock(h.clock))
	mem, _ := memreport.NewReporter(wsGuard, []*fsguard.ReadOnlyRootGuard{extraGuard}, h.clock, memreport.Config{})
	art := artifacts.NewResolver(wsGuard, []*fsguard.ReadOnlyRootGuard{extraGuard}, h.clock)
	uncachedSvc, err := NewDoctorService(Deps{
		CLI:              h.cli,
		Artifacts:        art,
		Crash:            h.crash,
		Serial:           serial,
		Memory:           mem,
		Workspace:        wsGuard,
		ExtraRoots:       []*fsguard.ReadOnlyRootGuard{extraGuard},
		Clock:            h.clock,
		MetadataCacheTTL: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	verCalls = 0
	mu.Unlock()
	_, _ = uncachedSvc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	_, _ = uncachedSvc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if verCalls != 2 {
		t.Fatalf("uncached MetadataCacheTTL=-1 verCalls = %d, want 2", verCalls)
	}
}

func TestSketchCompile_BuildPathLocking(t *testing.T) {
	t.Run("same build_path serializes", func(t *testing.T) {
		h := newTestHarness(t)
		buildDir := filepath.Join(h.ws, "shared-build")

		var (
			inFlight    atomic.Int32
			maxInFlight atomic.Int32
			firstEnter  = make(chan struct{}, 1)
			release     = make(chan struct{})
		)
		var once sync.Once
		h.cli.compileFn = func(_ context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			once.Do(func() {
				firstEnter <- struct{}{}
				<-release
			})
			time.Sleep(25 * time.Millisecond)
			inFlight.Add(-1)
			if err := os.MkdirAll(req.BuildPath, 0o755); err != nil {
				return nil, err
			}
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
					{Name: "text", Size: 1000, MaxSize: 10000},
					{Name: "data", Size: 100, MaxSize: 1000},
				},
			}, nil
		}

		var wg sync.WaitGroup
		errs := make(chan error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := h.svc.SketchCompile(context.Background(), CompileInput{
				SketchPath: h.sketchDir,
				FQBN:       "esp32:esp32:esp32",
				BuildPath:  buildDir,
			})
			errs <- err
		}()
		<-firstEnter
		go func() {
			defer wg.Done()
			_, err := h.svc.SketchCompile(context.Background(), CompileInput{
				SketchPath: h.sketchDir,
				FQBN:       "esp32:esp32:esp32",
				BuildPath:  buildDir,
			})
			errs <- err
		}()
		// Give second goroutine time to block on the lock.
		time.Sleep(40 * time.Millisecond)
		close(release)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("SketchCompile error = %v", err)
			}
		}
		if got := maxInFlight.Load(); got != 1 {
			t.Fatalf("max concurrent compiles on same build_path = %d, want 1", got)
		}
		h.svc.buildLocks.mu.Lock()
		remaining := len(h.svc.buildLocks.entries)
		h.svc.buildLocks.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("leaked buildLocks entries = %d, want 0", remaining)
		}
	})

	t.Run("different build_paths run in parallel", func(t *testing.T) {
		h := newTestHarness(t)
		buildA := filepath.Join(h.ws, "build-a")
		buildB := filepath.Join(h.ws, "build-b")

		var arrived atomic.Int32
		bothInside := make(chan struct{})
		h.cli.compileFn = func(_ context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
			if arrived.Add(1) == 2 {
				close(bothInside)
			}
			select {
			case <-bothInside:
			case <-time.After(2 * time.Second):
				return nil, errors.New("timed out waiting for parallel compile on distinct build_path")
			}
			return &arduino.CompileResult{
				Success:   false,
				FQBN:      req.FQBN,
				SketchDir: req.SketchDir,
				BuildPath: req.BuildPath,
			}, nil
		}

		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for _, bp := range []string{buildA, buildB} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := h.svc.SketchCompile(context.Background(), CompileInput{
					SketchPath: h.sketchDir,
					FQBN:       "esp32:esp32:esp32",
					BuildPath:  bp,
				})
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("parallel SketchCompile error = %v", err)
			}
		}
	})

	t.Run("waiter respects context cancellation without leaking lock", func(t *testing.T) {
		h := newTestHarness(t)
		buildDir := filepath.Join(h.ws, "cancel-build")

		holderEntered := make(chan struct{})
		holderRelease := make(chan struct{})
		var firstCall atomic.Bool
		h.cli.compileFn = func(_ context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
			if firstCall.CompareAndSwap(false, true) {
				close(holderEntered)
				<-holderRelease
			}
			return &arduino.CompileResult{
				Success:   false,
				FQBN:      req.FQBN,
				SketchDir: req.SketchDir,
				BuildPath: req.BuildPath,
			}, nil
		}

		holderDone := make(chan error, 1)
		go func() {
			_, err := h.svc.SketchCompile(context.Background(), CompileInput{
				SketchPath: h.sketchDir,
				FQBN:       "esp32:esp32:esp32",
				BuildPath:  buildDir,
			})
			holderDone <- err
		}()
		<-holderEntered

		waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		_, waitErr := h.svc.SketchCompile(waitCtx, CompileInput{
			SketchPath: h.sketchDir,
			FQBN:       "esp32:esp32:esp32",
			BuildPath:  buildDir,
		})
		if waitErr == nil || !errors.Is(waitErr, context.DeadlineExceeded) {
			t.Fatalf("waiting compile err = %v, want context.DeadlineExceeded", waitErr)
		}

		close(holderRelease)
		if err := <-holderDone; err != nil {
			t.Fatalf("holder compile error = %v", err)
		}

		h.svc.buildLocks.mu.Lock()
		remaining := len(h.svc.buildLocks.entries)
		h.svc.buildLocks.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("leaked buildLocks entries after cancel = %d, want 0", remaining)
		}

		// Subsequent compile on the same build_path succeeds immediately.
		nextCtx, nextCancel := context.WithTimeout(context.Background(), time.Second)
		defer nextCancel()
		if _, err := h.svc.SketchCompile(nextCtx, CompileInput{
			SketchPath: h.sketchDir,
			FQBN:       "esp32:esp32:esp32",
			BuildPath:  buildDir,
		}); err != nil {
			t.Fatalf("subsequent compile after cancel failed: %v", err)
		}
	})
}

func TestSerialMonitorWriteResetAndWait_ServiceForwarding(t *testing.T) {
	h := newTestHarness(t)
	p := validPort()
	pipe := newPipeSerialPort("booting\nREADY\n")
	h.opener.ports[strings.ToUpper(p)] = pipe

	// Validation errors before hitting coordinator.
	if _, err := h.svc.SerialMonitorWrite(context.Background(), SerialWriteInput{Port: "bad;port", Data: "AT"}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid write port, got %v", err)
	}
	if _, err := h.svc.SerialMonitorReset(context.Background(), SerialResetInput{Port: "bad;port"}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid reset port, got %v", err)
	}

	if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p}); err != nil {
		t.Fatalf("SerialMonitorStart failed: %v", err)
	}

	// Write forwarding.
	wOut, err := h.svc.SerialMonitorWrite(context.Background(), SerialWriteInput{
		Port:       p,
		Data:       "AT+GMR",
		LineEnding: serialmon.LineEndingCRLF,
	})
	if err != nil {
		t.Fatalf("SerialMonitorWrite failed: %v", err)
	}
	if wOut.BytesWritten != len("AT+GMR\r\n") || wOut.LineEnding != serialmon.LineEndingCRLF {
		t.Fatalf("unexpected SerialWriteOutput: %+v", wOut)
	}
	pipe.mu.Lock()
	gotWritten := string(pipe.written)
	pipe.mu.Unlock()
	if gotWritten != "AT+GMR\r\n" {
		t.Fatalf("pipe written = %q, want %q", gotWritten, "AT+GMR\r\n")
	}

	// Reset forwarding.
	rOut, err := h.svc.SerialMonitorReset(context.Background(), SerialResetInput{
		Port:    p,
		Mode:    serialmon.ResetModeESP32,
		PulseMS: 10,
	})
	if err != nil {
		t.Fatalf("SerialMonitorReset failed: %v", err)
	}
	if rOut.Mode != serialmon.ResetModeESP32 || rOut.PulseMS != 10 {
		t.Fatalf("unexpected SerialResetOutput: %+v", rOut)
	}
	pipe.mu.Lock()
	dtrLen, rtsLen := len(pipe.dtrLog), len(pipe.rtsLog)
	pipe.mu.Unlock()
	if dtrLen != 1 || rtsLen != 2 {
		t.Fatalf("expected 1 DTR and 2 RTS transitions, got dtr=%d rts=%d", dtrLen, rtsLen)
	}

	// Wait for reader goroutine to buffer initial lines (service test fakeClock.After fires immediately).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h.svc.serial.Status(p).Buffer.TotalEntries >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Read with wait_ms and until_pattern forwarding.
	readOut, err := h.svc.SerialMonitorRead(context.Background(), SerialReadInput{
		Port:         p,
		WaitMS:       1000,
		UntilPattern: "^READY$",
	})
	if err != nil {
		t.Fatalf("SerialMonitorRead failed: %v", err)
	}
	if !readOut.Matched || len(readOut.Entries) < 2 {
		t.Fatalf("expected matched READY entry, got %+v", readOut)
	}
}

func TestDoctorEnvironmentCheck_MultiRootWorkspaceSet(t *testing.T) {
	r1 := t.TempDir()
	r2 := t.TempDir()
	sketchInR2 := filepath.Join(r2, "blink")
	if err := os.MkdirAll(sketchInR2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sketchInR2, "blink.ino"), []byte("void setup(){}\nvoid loop(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wsSet, err := fsguard.NewWorkspaceSet([]string{r1, r2}, fsguard.WorkspaceSourceEnv, true)
	if err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{now: time.Date(2026, 12, 27, 20, 0, 0, 0, time.UTC)}
	mem, err := memreport.NewReporter(wsSet, nil, clk, memreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	art := artifacts.NewResolver(wsSet, nil, clk)
	cli := &fakeCLI{}
	svc, err := NewDoctorService(Deps{
		CLI:       cli,
		Artifacts: art,
		Crash:     &fakeCrashDecoder{},
		Serial:    serialmon.NewPortCoordinator(newFakeSerialOpener(), serialmon.WithClock(clk)),
		Memory:    mem,
		Workspace: wsSet,
		Clock:     clk,
		CLIBinary: "arduino-cli",
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil {
		t.Fatalf("DoctorEnvironmentCheck failed: %v", err)
	}
	roots := wsSet.Roots()
	if out.WorkspaceRoot != roots[0] {
		t.Fatalf("WorkspaceRoot = %q, want %q", out.WorkspaceRoot, roots[0])
	}
	if len(out.WorkspaceRoots) != 2 || out.WorkspaceRoots[0] != roots[0] || out.WorkspaceRoots[1] != roots[1] {
		t.Fatalf("WorkspaceRoots = %v, want %v", out.WorkspaceRoots, roots)
	}
	if out.WorkspaceSource != string(fsguard.WorkspaceSourceEnv) {
		t.Fatalf("WorkspaceSource = %q, want env", out.WorkspaceSource)
	}
}

func TestDoctorService_DiscoveryAndCoreCacheSharing(t *testing.T) {
	h := newTestHarness(t)
	var coreCalls atomic.Int32
	h.cli.coreListFn = func(_ context.Context) ([]arduino.InstalledCore, error) {
		n := coreCalls.Add(1)
		if n == 1 {
			return []arduino.InstalledCore{{ID: "arduino:avr", InstalledVersion: "1.8.6"}}, nil
		}
		return []arduino.InstalledCore{{ID: "esp32:esp32", InstalledVersion: "3.1.1"}}, nil
	}
	h.cli.boardListAllFn = func(_ context.Context, req arduino.BoardListAllRequest) ([]arduino.BoardSummary, error) {
		if req.Query != "esp32" || !req.ShowHidden {
			t.Errorf("unexpected BoardListAllRequest: %+v", req)
		}
		return nil, nil
	}
	h.cli.boardDetailsFn = func(_ context.Context, fqbn string) (*arduino.BoardDetails, error) {
		return &arduino.BoardDetails{FQBN: fqbn, Name: "Arduino Nano"}, nil
	}
	h.cli.libListFn = func(_ context.Context, req arduino.LibListRequest) ([]arduino.InstalledLibrary, error) {
		if !req.All || !req.Updatable {
			t.Errorf("unexpected LibListRequest: %+v", req)
		}
		return nil, nil
	}
	h.cli.libSearchFn = func(_ context.Context, req arduino.LibSearchRequest) (*arduino.LibSearchResult, error) {
		if req.Limit != 25 || req.Query != "wifi" {
			t.Errorf("unexpected LibSearchRequest: %+v", req)
		}
		return &arduino.LibSearchResult{Query: req.Query}, nil
	}

	// BoardListAll normalizes nil to non-nil slice.
	allOut, err := h.svc.BoardListAll(context.Background(), BoardListAllInput{Query: "esp32", ShowHidden: true})
	if err != nil || allOut.Boards == nil {
		t.Fatalf("BoardListAll = (%+v, %v), want non-nil slice", allOut, err)
	}
	detOut, err := h.svc.BoardDetails(context.Background(), BoardDetailsInput{FQBN: "arduino:avr:nano"})
	if err != nil || detOut.Name != "Arduino Nano" {
		t.Fatalf("BoardDetails = (%+v, %v)", detOut, err)
	}
	libOut, err := h.svc.LibList(context.Background(), LibListInput{All: true, Updatable: true})
	if err != nil || libOut.Libraries == nil {
		t.Fatalf("LibList = (%+v, %v), want non-nil slice", libOut, err)
	}
	searchOut, err := h.svc.LibSearch(context.Background(), LibSearchInput{Query: "wifi"})
	if err != nil || searchOut.Libraries == nil {
		t.Fatalf("LibSearch = (%+v, %v), want non-nil slice", searchOut, err)
	}

	// Validation errors on LibSearch.
	if _, err := h.svc.LibSearch(context.Background(), LibSearchInput{Query: "-bad"}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("LibSearch(-bad) err=%v, want ErrValidation", err)
	}
	if _, err := h.svc.LibSearch(context.Background(), LibSearchInput{Query: "wifi", Limit: 101}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("LibSearch(limit=101) err=%v, want ErrValidation", err)
	}
	if _, err := h.svc.LibSearch(context.Background(), LibSearchInput{Query: "wifi", TimeoutSeconds: -1}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("LibSearch(timeout=-1) err=%v, want ErrValidation", err)
	}

	// CoreList shares metaCache with DoctorEnvironmentCheck.
	c1, err := h.svc.CoreList(context.Background(), CoreListInput{})
	if err != nil || len(c1.Cores) != 1 || c1.Cores[0].ID != "arduino:avr" || coreCalls.Load() != 1 {
		t.Fatalf("first CoreList = (%+v, %v), calls=%d", c1, err, coreCalls.Load())
	}
	c2, err := h.svc.CoreList(context.Background(), CoreListInput{})
	if err != nil || c2.Cores[0].ID != "arduino:avr" || coreCalls.Load() != 1 {
		t.Fatalf("cached CoreList should reuse cache: (%+v, %v), calls=%d", c2, err, coreCalls.Load())
	}
	envOut, err := h.svc.DoctorEnvironmentCheck(context.Background(), EnvironmentCheckInput{})
	if err != nil || len(envOut.InstalledCores) != 1 || envOut.InstalledCores[0].ID != "arduino:avr" || coreCalls.Load() != 1 {
		t.Fatalf("DoctorEnvironmentCheck should reuse shared core cache: (%+v, %v), calls=%d", envOut, err, coreCalls.Load())
	}
	c3, err := h.svc.CoreList(context.Background(), CoreListInput{Refresh: true})
	if err != nil || c3.Cores[0].ID != "esp32:esp32" || coreCalls.Load() != 2 {
		t.Fatalf("refreshed CoreList = (%+v, %v), calls=%d", c3, err, coreCalls.Load())
	}
}

func TestDoctorService_PkgLockSerializationAndCancel(t *testing.T) {
	h := newTestHarness(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	track := func() func() {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		return func() { inFlight.Add(-1) }
	}

	h.cli.coreInstallFn = func(_ context.Context, req arduino.CoreInstallRequest) (*arduino.CoreInstallResult, error) {
		done := track()
		defer done()
		close(entered)
		<-release
		return &arduino.CoreInstallResult{CoreSpec: req.CoreSpec}, nil
	}
	h.cli.libInstallFn = func(_ context.Context, req arduino.LibInstallRequest) (*arduino.LibInstallResult, error) {
		done := track()
		defer done()
		return &arduino.LibInstallResult{LibrarySpec: req.LibrarySpec}, nil
	}

	// Start core install holding pkgLock.
	coreErrCh := make(chan error, 1)
	go func() {
		_, err := h.svc.CoreInstall(context.Background(), CoreInstallInput{CoreSpec: "arduino:avr"})
		coreErrCh <- err
	}()
	<-entered

	// Invalid inputs fail validation BEFORE waiting on pkgLock.
	if _, err := h.svc.CoreInstall(context.Background(), CoreInstallInput{CoreSpec: "https://bad"}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("invalid CoreInstall should fail before lock, got %v", err)
	}
	if _, err := h.svc.LibInstall(context.Background(), LibInstallInput{LibrarySpec: "bad.zip"}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("invalid LibInstall should fail before lock, got %v", err)
	}

	// Pre-canceled context fast-fails immediately.
	preCanceled, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	if _, err := h.svc.LibInstall(preCanceled, LibInstallInput{LibrarySpec: "ArduinoJson"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled LibInstall err=%v, want context.Canceled", err)
	}

	// Blocked waiter cancels cleanly.
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelWait()
	if _, err := h.svc.LibInstall(waitCtx, LibInstallInput{LibrarySpec: "ArduinoJson"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked LibInstall timeout err=%v, want DeadlineExceeded", err)
	}

	// Concurrent lib install waits until core install releases lock.
	libErrCh := make(chan error, 1)
	go func() {
		_, err := h.svc.LibInstall(context.Background(), LibInstallInput{LibrarySpec: "ArduinoJson"})
		libErrCh <- err
	}()
	time.Sleep(25 * time.Millisecond)
	if inFlight.Load() != 1 {
		t.Fatalf("expected only 1 mutating package op in flight, got %d", inFlight.Load())
	}
	close(release)
	if err := <-coreErrCh; err != nil {
		t.Fatalf("CoreInstall error = %v", err)
	}
	if err := <-libErrCh; err != nil {
		t.Fatalf("LibInstall error = %v", err)
	}
	if maxInFlight.Load() != 1 {
		t.Fatalf("maxInFlight = %d, want 1 (pkgLock must serialize core_install and lib_install)", maxInFlight.Load())
	}
}

func TestDoctorService_CoresGenInvalidationAndRaceFree(t *testing.T) {
	t.Run("CoreInstall invalidates cache on both success and failure", func(t *testing.T) {
		h := newTestHarness(t)
		var listCalls atomic.Int32
		h.cli.coreListFn = func(_ context.Context) ([]arduino.InstalledCore, error) {
			n := listCalls.Add(1)
			return []arduino.InstalledCore{{ID: "core-v", InstalledVersion: string(rune('0' + n))}}, nil
		}
		// Seed cache.
		if _, err := h.svc.CoreList(context.Background(), CoreListInput{}); err != nil {
			t.Fatal(err)
		}
		if listCalls.Load() != 1 {
			t.Fatalf("calls=%d, want 1", listCalls.Load())
		}
		// Success invalidates.
		if _, err := h.svc.CoreInstall(context.Background(), CoreInstallInput{CoreSpec: "arduino:avr"}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.CoreList(context.Background(), CoreListInput{}); err != nil {
			t.Fatal(err)
		}
		if listCalls.Load() != 2 {
			t.Fatalf("calls=%d after CoreInstall success, want 2", listCalls.Load())
		}
		// Failure ALSO invalidates.
		h.cli.coreInstallFn = func(_ context.Context, _ arduino.CoreInstallRequest) (*arduino.CoreInstallResult, error) {
			return nil, domain.NewError(domain.ErrInstallFailed, "partial failure", "retry")
		}
		if _, err := h.svc.CoreInstall(context.Background(), CoreInstallInput{CoreSpec: "esp32:esp32"}); !domain.IsCode(err, domain.ErrInstallFailed) {
			t.Fatalf("expected ErrInstallFailed, got %v", err)
		}
		if _, err := h.svc.CoreList(context.Background(), CoreListInput{}); err != nil {
			t.Fatal(err)
		}
		if listCalls.Load() != 3 {
			t.Fatalf("calls=%d after CoreInstall failure, want 3", listCalls.Load())
		}
	})

	t.Run("in-flight CoreList started before CoreInstall cannot overwrite invalidated cache", func(t *testing.T) {
		h := newTestHarness(t)
		listStarted := make(chan struct{})
		releaseStaleList := make(chan struct{})
		var listCalls atomic.Int32
		h.cli.coreListFn = func(_ context.Context) ([]arduino.InstalledCore, error) {
			n := listCalls.Add(1)
			if n == 1 {
				close(listStarted)
				<-releaseStaleList
				return []arduino.InstalledCore{{ID: "stale:core", InstalledVersion: "0.1.0"}}, nil
			}
			return []arduino.InstalledCore{{ID: "fresh:core", InstalledVersion: "2.0.0"}}, nil
		}

		staleDone := make(chan error, 1)
		go func() {
			_, err := h.svc.CoreList(context.Background(), CoreListInput{})
			staleDone <- err
		}()
		<-listStarted

		// CoreInstall runs and invalidates cache (bumping coresGen) while stale CoreList is in flight.
		if _, err := h.svc.CoreInstall(context.Background(), CoreInstallInput{CoreSpec: "fresh:core"}); err != nil {
			t.Fatal(err)
		}
		// Now let the stale CoreList finish and try to store its stale snapshot.
		close(releaseStaleList)
		if err := <-staleDone; err != nil {
			t.Fatal(err)
		}

		// Subsequent CoreList MUST miss the cache and observe fresh:core.
		out, err := h.svc.CoreList(context.Background(), CoreListInput{})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Cores) != 1 || out.Cores[0].ID != "fresh:core" {
			t.Fatalf("got stale cache after generation-stamped invalidation: %+v", out.Cores)
		}
		if listCalls.Load() != 2 {
			t.Fatalf("calls=%d, want 2", listCalls.Load())
		}
	})
}
