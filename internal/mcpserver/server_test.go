package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/memreport"
	"github.com/leonardodslourenco/arduino-mcp/internal/serialmon"
	"github.com/leonardodslourenco/arduino-mcp/internal/service"
)

type fakeService struct {
	envFn          func(context.Context, service.EnvironmentCheckInput) (*service.EnvironmentCheckOutput, error)
	boardsFn       func(context.Context, service.BoardListInput) (*service.BoardListOutput, error)
	boardListAllFn func(context.Context, service.BoardListAllInput) (*service.BoardListAllOutput, error)
	boardDetailsFn func(context.Context, service.BoardDetailsInput) (*service.BoardDetailsOutput, error)
	coreListFn     func(context.Context, service.CoreListInput) (*service.CoreListOutput, error)
	coreInstallFn  func(context.Context, service.CoreInstallInput) (*service.CoreInstallOutput, error)
	libListFn      func(context.Context, service.LibListInput) (*service.LibListOutput, error)
	libSearchFn    func(context.Context, service.LibSearchInput) (*service.LibSearchOutput, error)
	libInstallFn   func(context.Context, service.LibInstallInput) (*service.LibInstallOutput, error)
	compileFn      func(context.Context, service.CompileInput) (*service.CompileOutput, error)
	uploadFn       func(context.Context, service.UploadInput) (*service.UploadOutput, error)
	startFn        func(context.Context, service.SerialStartInput) (*service.SerialStatusOutput, error)
	readFn         func(context.Context, service.SerialReadInput) (*service.SerialReadOutput, error)
	writeFn        func(context.Context, service.SerialWriteInput) (*service.SerialWriteOutput, error)
	resetFn        func(context.Context, service.SerialResetInput) (*service.SerialResetOutput, error)
	stopFn         func(context.Context, service.SerialStopInput) (*service.SerialStatusOutput, error)
	diagFn         func(context.Context, service.SerialDiagnoseInput) (*serialmon.DiagnoseReport, error)
	crashFn        func(context.Context, service.CrashDecodeInput) (*service.CrashDecodeOutput, error)
	memFn          func(context.Context, service.MemoryReportInput) (*service.MemoryReportOutput, error)
	wbSnapFn       func(context.Context, service.WorkbenchSnapshotInput) (*service.WorkbenchSnapshotOutput, error)
	wbDemoFn       func(context.Context) (*service.WorkbenchSnapshotOutput, error)
}

func (f *fakeService) DoctorEnvironmentCheck(ctx context.Context, in service.EnvironmentCheckInput) (*service.EnvironmentCheckOutput, error) {
	if f.envFn != nil {
		return f.envFn(ctx, in)
	}
	return &service.EnvironmentCheckOutput{OK: true, CLIBinary: "arduino-cli", CLIVersion: "1.1.1"}, nil
}
func (f *fakeService) BoardList(ctx context.Context, in service.BoardListInput) (*service.BoardListOutput, error) {
	if f.boardsFn != nil {
		return f.boardsFn(ctx, in)
	}
	return &service.BoardListOutput{}, nil
}
func (f *fakeService) BoardListAll(ctx context.Context, in service.BoardListAllInput) (*service.BoardListAllOutput, error) {
	if f.boardListAllFn != nil {
		return f.boardListAllFn(ctx, in)
	}
	return &service.BoardListAllOutput{Boards: []arduino.BoardSummary{}}, nil
}
func (f *fakeService) BoardDetails(ctx context.Context, in service.BoardDetailsInput) (*service.BoardDetailsOutput, error) {
	if f.boardDetailsFn != nil {
		return f.boardDetailsFn(ctx, in)
	}
	return &service.BoardDetailsOutput{BoardDetails: &arduino.BoardDetails{FQBN: in.FQBN}}, nil
}
func (f *fakeService) CoreList(ctx context.Context, in service.CoreListInput) (*service.CoreListOutput, error) {
	if f.coreListFn != nil {
		return f.coreListFn(ctx, in)
	}
	return &service.CoreListOutput{Cores: []arduino.InstalledCore{}}, nil
}
func (f *fakeService) CoreInstall(ctx context.Context, in service.CoreInstallInput) (*service.CoreInstallOutput, error) {
	if f.coreInstallFn != nil {
		return f.coreInstallFn(ctx, in)
	}
	return &service.CoreInstallOutput{CoreSpec: in.CoreSpec, UpdatedIndex: in.UpdateIndex}, nil
}
func (f *fakeService) LibList(ctx context.Context, in service.LibListInput) (*service.LibListOutput, error) {
	if f.libListFn != nil {
		return f.libListFn(ctx, in)
	}
	return &service.LibListOutput{Libraries: []arduino.InstalledLibrary{}}, nil
}
func (f *fakeService) LibSearch(ctx context.Context, in service.LibSearchInput) (*service.LibSearchOutput, error) {
	if f.libSearchFn != nil {
		return f.libSearchFn(ctx, in)
	}
	return &service.LibSearchOutput{Query: in.Query, Libraries: []arduino.LibrarySearchHit{}}, nil
}
func (f *fakeService) LibInstall(ctx context.Context, in service.LibInstallInput) (*service.LibInstallOutput, error) {
	if f.libInstallFn != nil {
		return f.libInstallFn(ctx, in)
	}
	return &service.LibInstallOutput{LibrarySpec: in.LibrarySpec, UpdatedIndex: in.UpdateIndex, NoDeps: in.NoDeps}, nil
}
func (f *fakeService) SketchCompile(ctx context.Context, in service.CompileInput) (*service.CompileOutput, error) {
	if f.compileFn != nil {
		return f.compileFn(ctx, in)
	}
	return &service.CompileOutput{Success: true, FQBN: in.FQBN}, nil
}
func (f *fakeService) SketchUpload(ctx context.Context, in service.UploadInput) (*service.UploadOutput, error) {
	if f.uploadFn != nil {
		return f.uploadFn(ctx, in)
	}
	return &service.UploadOutput{Success: true, FQBN: in.FQBN, Port: in.Port, FinalPortState: domain.PortStateClosed}, nil
}
func (f *fakeService) SerialMonitorStart(ctx context.Context, in service.SerialStartInput) (*service.SerialStatusOutput, error) {
	if f.startFn != nil {
		return f.startFn(ctx, in)
	}
	return &service.SerialStatusOutput{PortStatus: serialmon.PortStatus{Port: in.Port, State: domain.PortStateMonitoring}}, nil
}
func (f *fakeService) SerialMonitorRead(ctx context.Context, in service.SerialReadInput) (*service.SerialReadOutput, error) {
	if f.readFn != nil {
		return f.readFn(ctx, in)
	}
	return &service.SerialReadOutput{Port: in.Port}, nil
}
func (f *fakeService) SerialMonitorWrite(ctx context.Context, in service.SerialWriteInput) (*service.SerialWriteOutput, error) {
	if f.writeFn != nil {
		return f.writeFn(ctx, in)
	}
	return &service.SerialWriteOutput{WriteResult: serialmon.WriteResult{Port: in.Port, BytesWritten: len(in.Data) + 1, LineEnding: serialmon.LineEndingLF}}, nil
}
func (f *fakeService) SerialMonitorReset(ctx context.Context, in service.SerialResetInput) (*service.SerialResetOutput, error) {
	if f.resetFn != nil {
		return f.resetFn(ctx, in)
	}
	return &service.SerialResetOutput{ResetResult: serialmon.ResetResult{Port: in.Port, Mode: serialmon.ResetModeESP32, PulseMS: serialmon.DefaultResetPulseMS}}, nil
}
func (f *fakeService) SerialMonitorStop(ctx context.Context, in service.SerialStopInput) (*service.SerialStatusOutput, error) {
	if f.stopFn != nil {
		return f.stopFn(ctx, in)
	}
	return &service.SerialStatusOutput{PortStatus: serialmon.PortStatus{Port: in.Port, State: domain.PortStateClosed}}, nil
}
func (f *fakeService) SerialDiagnose(ctx context.Context, in service.SerialDiagnoseInput) (*serialmon.DiagnoseReport, error) {
	if f.diagFn != nil {
		return f.diagFn(ctx, in)
	}
	return &serialmon.DiagnoseReport{Port: in.Port, State: domain.PortStateClosed}, nil
}
func (f *fakeService) CrashDecode(ctx context.Context, in service.CrashDecodeInput) (*service.CrashDecodeOutput, error) {
	if f.crashFn != nil {
		return f.crashFn(ctx, in)
	}
	return &service.CrashDecodeOutput{Source: "raw"}, nil
}
func (f *fakeService) MemoryReport(ctx context.Context, in service.MemoryReportInput) (*service.MemoryReportOutput, error) {
	if f.memFn != nil {
		return f.memFn(ctx, in)
	}
	return &service.MemoryReportOutput{
		Snapshot: &memreport.Snapshot{SchemaVersion: 1, OverallStatus: memreport.StatusOK},
	}, nil
}
func (f *fakeService) WorkbenchSnapshot(ctx context.Context, in service.WorkbenchSnapshotInput) (*service.WorkbenchSnapshotOutput, error) {
	if f.wbSnapFn != nil {
		return f.wbSnapFn(ctx, in)
	}
	return &service.WorkbenchSnapshotOutput{Demo: false}, nil
}
func (f *fakeService) WorkbenchDemoData(ctx context.Context) (*service.WorkbenchSnapshotOutput, error) {
	if f.wbDemoFn != nil {
		return f.wbDemoFn(ctx)
	}
	return &service.WorkbenchSnapshotOutput{Demo: true}, nil
}

type teeWriteCloser struct {
	io.WriteCloser
	mu  sync.Mutex
	buf bytes.Buffer
}

func (t *teeWriteCloser) Write(p []byte) (int, error) {
	t.mu.Lock()
	_, _ = t.buf.Write(p)
	t.mu.Unlock()
	return t.WriteCloser.Write(p)
}

func (t *teeWriteCloser) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}

func TestServer_ProtocolToolsErrorsAndIsolation(t *testing.T) {
	// Capture os.Stdout and swap to stderr-equivalent buffer just like main.go.
	origStdout := os.Stdout
	var fakeStderr bytes.Buffer
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderrDone sync.WaitGroup
	stderrDone.Add(1)
	go func() {
		defer stderrDone.Done()
		_, _ = io.Copy(&fakeStderr, rErr)
	}()
	os.Stdout = wErr
	t.Cleanup(func() {
		os.Stdout = origStdout
		_ = wErr.Close()
		stderrDone.Wait()
		_ = rErr.Close()
	})

	logger := slog.New(slog.NewJSONHandler(wErr, &slog.HandlerOptions{Level: slog.LevelDebug}))

	svc := &fakeService{
		compileFn: func(context.Context, service.CompileInput) (*service.CompileOutput, error) {
			return nil, domain.NewError(domain.ErrStaleELF, "elf is outdated", "Recompile via sketch_compile.")
		},
		crashFn: func(context.Context, service.CrashDecodeInput) (*service.CrashDecodeOutput, error) {
			return nil, errors.New("super secret internal stack trace")
		},
	}

	var shutdownCalls atomic.Int32
	var shutdownHadDeadline atomic.Bool
	srv, err := New(svc, Options{
		Version: "0.1.0-test",
		Logger:  logger,
		OnShutdown: func(ctx context.Context) error {
			shutdownCalls.Add(1)
			if _, ok := ctx.Deadline(); ok && ctx.Err() == nil {
				shutdownHadDeadline.Store(true)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	capturedOut := &teeWriteCloser{WriteCloser: s2cW}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	serverDone := make(chan error, 1)
	go func() {
		serverDone <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: capturedOut})
	}()

	// Fire noisy logs and fmt.Println concurrently after stdout swap.
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		for i := 0; i < 20; i++ {
			logger.Debug("debug noise", "iter", i)
			logger.Error("error noise", "iter", i)
			fmt.Println("STDOUT_GUARD_NOISE", i)
		}
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		t.Fatalf("client.Connect() error = %v", err)
	}

	// 1. Verify exact 22 registered tool names.
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools() error = %v", err)
	}
	gotNames := make([]string, 0, len(listRes.Tools))
	for _, tool := range listRes.Tools {
		gotNames = append(gotNames, tool.Name)
	}
	sort.Strings(gotNames)
	wantNames := []string{
		"board_details",
		"board_list",
		"board_listall",
		"core_install",
		"core_list",
		"crash_decode",
		"doctor_environment_check",
		"lib_install",
		"lib_list",
		"lib_search",
		"memory_report",
		"open_workbench",
		"serial_diagnose",
		"serial_monitor_read",
		"serial_monitor_reset",
		"serial_monitor_start",
		"serial_monitor_stop",
		"serial_monitor_write",
		"sketch_compile",
		"sketch_upload",
		"workbench_demo_data",
		"workbench_refresh",
	}
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("tools = %v, want %v", gotNames, wantNames)
	}

	// 2. Call success tool.
	okRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "doctor_environment_check",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool(doctor_environment_check) error = %v", err)
	}
	if okRes.IsError || len(okRes.Content) == 0 {
		t.Fatalf("expected success result, got %+v", okRes)
	}

	// 3. Call DoctorError tool -> IsError: true with structured DoctorError JSON.
	docErrRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sketch_compile",
		Arguments: map[string]any{
			"sketch_path": "blink",
			"fqbn":        "esp32:esp32:esp32",
		},
	})
	if err != nil {
		t.Fatalf("CallTool(sketch_compile) protocol error = %v", err)
	}
	if !docErrRes.IsError || len(docErrRes.Content) == 0 {
		t.Fatalf("expected IsError=true result, got %+v", docErrRes)
	}
	tc, ok := docErrRes.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", docErrRes.Content[0])
	}
	var parsedErr domain.DoctorError
	if err := json.Unmarshal([]byte(tc.Text), &parsedErr); err != nil {
		t.Fatalf("failed to parse DoctorError JSON %q: %v", tc.Text, err)
	}
	if parsedErr.Code != domain.ErrStaleELF {
		t.Fatalf("DoctorError.Code = %q, want %q", parsedErr.Code, domain.ErrStaleELF)
	}

	// 4. Call unexpected error tool -> sanitized INTERNAL_ERROR JSON (no secret leaked).
	intErrRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "crash_decode",
		Arguments: map[string]any{
			"sketch_path": "blink",
			"crash_log":   "Guru Meditation Error",
		},
	})
	if err != nil {
		t.Fatalf("CallTool(crash_decode) protocol error = %v", err)
	}
	if !intErrRes.IsError || len(intErrRes.Content) == 0 {
		t.Fatalf("expected IsError=true for unexpected error, got %+v", intErrRes)
	}
	tc2 := intErrRes.Content[0].(*mcp.TextContent)
	if strings.Contains(tc2.Text, "super secret internal stack trace") {
		t.Fatalf("internal error text leaked to MCP client: %s", tc2.Text)
	}
	var parsedInt domain.DoctorError
	if err := json.Unmarshal([]byte(tc2.Text), &parsedInt); err != nil {
		t.Fatalf("failed to parse sanitized DoctorError JSON %q: %v", tc2.Text, err)
	}
	if parsedInt.Code != domain.ErrInternal {
		t.Fatalf("sanitized code = %q, want %q", parsedInt.Code, domain.ErrInternal)
	}

	<-logDone
	_ = session.Close()
	_ = c2sW.Close()

	select {
	case <-serverDone:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down on EOF")
	}

	// Verify OnShutdown called once with live deadline context.
	if shutdownCalls.Load() != 1 {
		t.Fatalf("OnShutdown calls = %d, want 1", shutdownCalls.Load())
	}
	if !shutdownHadDeadline.Load() {
		t.Fatalf("OnShutdown context did not have a live deadline")
	}

	// Verify every non-empty line written to captured MCP stdout is valid JSON-RPC.
	lines := strings.Split(strings.TrimSpace(capturedOut.String()), "\n")
	if len(lines) == 0 {
		t.Fatal("expected JSON-RPC output on MCP stdout")
	}
	for i, line := range lines {
		if strings.Contains(line, "STDOUT_GUARD_NOISE") || strings.Contains(line, "debug noise") {
			t.Fatalf("non-JSON-RPC noise leaked onto MCP stdout line %d: %s", i, line)
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("line %d on MCP stdout is not valid JSON: %q (%v)", i, line, err)
		}
		if frame["jsonrpc"] != "2.0" {
			t.Fatalf("line %d missing jsonrpc=2.0: %q", i, line)
		}
	}
}

func TestServer_OnShutdownOnContextCancel(t *testing.T) {
	var calls atomic.Int32
	var hadLiveDeadline atomic.Bool
	srv, err := New(&fakeService{}, Options{
		OnShutdown: func(ctx context.Context) error {
			calls.Add(1)
			if _, ok := ctx.Deadline(); ok && ctx.Err() == nil {
				hadLiveDeadline.Store(true)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer c2sW.Close()
	defer s2cR.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not exit on context cancel")
	}
	if calls.Load() != 1 || !hadLiveDeadline.Load() {
		t.Fatalf("OnShutdown calls=%d hadLiveDeadline=%v, want 1/true", calls.Load(), hadLiveDeadline.Load())
	}
}

func TestServer_ToolPanicRecovery(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelError}))
	svc := &fakeService{
		compileFn: func(context.Context, service.CompileInput) (*service.CompileOutput, error) {
			panic("boom-sensitive-detail")
		},
	}
	srv, err := New(svc, Options{Logger: logger})
	if err != nil {
		t.Fatal(err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	serverDone := make(chan error, 1)
	go func() {
		serverDone <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "panic-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}

	panicRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sketch_compile",
		Arguments: map[string]any{
			"sketch_path": "blink",
			"fqbn":        "esp32:esp32:esp32",
		},
	})
	if err != nil {
		t.Fatalf("CallTool(panicking) protocol error = %v", err)
	}
	if !panicRes.IsError || len(panicRes.Content) == 0 {
		t.Fatalf("expected IsError=true on panic, got %+v", panicRes)
	}
	tc, ok := panicRes.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", panicRes.Content[0])
	}
	if strings.Contains(tc.Text, "boom-sensitive-detail") {
		t.Fatalf("panic detail leaked to MCP client: %s", tc.Text)
	}
	var parsedErr domain.DoctorError
	if err := json.Unmarshal([]byte(tc.Text), &parsedErr); err != nil {
		t.Fatalf("unmarshal error payload %q: %v", tc.Text, err)
	}
	if parsedErr.Code != domain.ErrInternal {
		t.Fatalf("code = %q, want %q", parsedErr.Code, domain.ErrInternal)
	}

	// Subsequent tool calls must still succeed.
	okRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "doctor_environment_check",
		Arguments: map[string]any{},
	})
	if err != nil || okRes.IsError {
		t.Fatalf("subsequent call failed: res=%+v err=%v", okRes, err)
	}

	_ = session.Close()
	_ = c2sW.Close()
	select {
	case <-serverDone:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down cleanly")
	}

	if !strings.Contains(logBuf.String(), "boom-sensitive-detail") {
		t.Fatalf("expected panic logged to stderr logger, got %q", logBuf.String())
	}
}

func TestServer_DefaultVersion(t *testing.T) {
	srv, err := New(&fakeService{}, Options{})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	serverDone := make(chan error, 1)
	go func() {
		serverDone <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "version-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		_ = c2sW.Close()
		_ = s2cR.Close()
		t.Fatalf("client.Connect() error = %v", err)
	}
	initRes := session.InitializeResult()
	if initRes == nil || initRes.ServerInfo == nil {
		t.Fatalf("InitializeResult().ServerInfo = nil, want version %q", "1.3.1")
	}
	if initRes.ServerInfo.Version != "1.3.1" {
		t.Errorf("ServerInfo.Version = %q, want %q", initRes.ServerInfo.Version, "1.3.1")
	}

	_ = session.Close()
	_ = c2sW.Close()
	select {
	case <-serverDone:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down cleanly")
	}
}

func TestServer_ToolAnnotations(t *testing.T) {
	srv, err := New(&fakeService{}, Options{})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	serverDone := make(chan error, 1)
	go func() {
		serverDone <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "annotations-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		_ = c2sW.Close()
		_ = s2cR.Close()
		t.Fatalf("client.Connect() error = %v", err)
	}
	defer func() {
		_ = session.Close()
		_ = c2sW.Close()
		select {
		case <-serverDone:
		case <-time.After(5 * time.Second):
			t.Fatal("server did not shut down cleanly")
		}
	}()

	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools() error = %v", err)
	}

	type wantAnnot struct {
		readOnly    bool
		destructive bool
		idempotent  bool
		openWorld   bool
	}
	want := map[string]wantAnnot{
		"doctor_environment_check": {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"board_list":               {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"board_listall":            {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"board_details":            {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"core_list":                {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"core_install":             {readOnly: false, destructive: false, idempotent: true, openWorld: true},
		"lib_list":                 {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"lib_search":               {readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"lib_install":              {readOnly: false, destructive: false, idempotent: true, openWorld: true},
		"serial_monitor_read":      {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"serial_diagnose":          {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"crash_decode":             {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"memory_report":            {readOnly: false, destructive: false, idempotent: true, openWorld: false},
		"sketch_compile":           {readOnly: false, destructive: false, idempotent: true, openWorld: false},
		"sketch_upload":            {readOnly: false, destructive: true, idempotent: false, openWorld: false},
		"serial_monitor_start":     {readOnly: false, destructive: false, idempotent: false, openWorld: false},
		"serial_monitor_write":     {readOnly: false, destructive: false, idempotent: false, openWorld: false},
		"serial_monitor_reset":     {readOnly: false, destructive: true, idempotent: false, openWorld: false},
		"serial_monitor_stop":      {readOnly: false, destructive: false, idempotent: true, openWorld: false},
		"open_workbench":           {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"workbench_refresh":        {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"workbench_demo_data":      {readOnly: true, destructive: false, idempotent: true, openWorld: false},
	}

	if len(listRes.Tools) != len(want) {
		t.Fatalf("len(Tools) = %d, want %d", len(listRes.Tools), len(want))
	}

	seen := make(map[string]bool, len(want))
	for _, tool := range listRes.Tools {
		exp, ok := want[tool.Name]
		if !ok {
			t.Errorf("unexpected tool %q", tool.Name)
			continue
		}
		seen[tool.Name] = true
		if tool.Annotations == nil {
			t.Errorf("tool %q: Annotations is nil", tool.Name)
			continue
		}
		if tool.Annotations.ReadOnlyHint != exp.readOnly {
			t.Errorf("tool %q: ReadOnlyHint = %v, want %v", tool.Name, tool.Annotations.ReadOnlyHint, exp.readOnly)
		}
		if tool.Annotations.DestructiveHint == nil {
			t.Errorf("tool %q: DestructiveHint is nil", tool.Name)
		} else if *tool.Annotations.DestructiveHint != exp.destructive {
			t.Errorf("tool %q: DestructiveHint = %v, want %v", tool.Name, *tool.Annotations.DestructiveHint, exp.destructive)
		}
		if tool.Annotations.IdempotentHint != exp.idempotent {
			t.Errorf("tool %q: IdempotentHint = %v, want %v", tool.Name, tool.Annotations.IdempotentHint, exp.idempotent)
		}
		if tool.Annotations.OpenWorldHint == nil {
			t.Errorf("tool %q: OpenWorldHint is nil", tool.Name)
		} else if *tool.Annotations.OpenWorldHint != exp.openWorld {
			t.Errorf("tool %q: OpenWorldHint = %v, want %v", tool.Name, *tool.Annotations.OpenWorldHint, exp.openWorld)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("missing expected tool %q", name)
		}
	}
}

func TestServer_SerialWriteResetAndReadWaitTools(t *testing.T) {
	var gotRead service.SerialReadInput
	var gotWrite service.SerialWriteInput
	var gotReset service.SerialResetInput

	svc := &fakeService{
		readFn: func(_ context.Context, in service.SerialReadInput) (*service.SerialReadOutput, error) {
			gotRead = in
			return &service.SerialReadOutput{
				Port: in.Port,
				ReadResult: serialmon.ReadResult{
					Entries: []serialmon.LogEntry{{Seq: 1, Text: "READY"}},
					Matched: true,
				},
			}, nil
		},
		writeFn: func(_ context.Context, in service.SerialWriteInput) (*service.SerialWriteOutput, error) {
			gotWrite = in
			return &service.SerialWriteOutput{
				WriteResult: serialmon.WriteResult{
					Port:         in.Port,
					BytesWritten: len(in.Data) + 2,
					LineEnding:   in.LineEnding,
				},
			}, nil
		},
		resetFn: func(_ context.Context, in service.SerialResetInput) (*service.SerialResetOutput, error) {
			gotReset = in
			return &service.SerialResetOutput{
				ResetResult: serialmon.ResetResult{
					Port:    in.Port,
					Mode:    in.Mode,
					PulseMS: in.PulseMS,
				},
			}, nil
		},
	}

	srv, err := New(svc, Options{})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	serverDone := make(chan error, 1)
	go func() {
		serverDone <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "serial-tools-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		_ = c2sW.Close()
		_ = s2cR.Close()
		t.Fatalf("client.Connect() error = %v", err)
	}
	defer func() {
		_ = session.Close()
		_ = c2sW.Close()
		select {
		case <-serverDone:
		case <-time.After(5 * time.Second):
			t.Fatal("server did not shut down cleanly")
		}
	}()

	wRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "serial_monitor_write",
		Arguments: map[string]any{
			"port":        "COM5",
			"data":        "help",
			"line_ending": "crlf",
		},
	})
	if err != nil || wRes.IsError {
		t.Fatalf("serial_monitor_write failed: res=%+v err=%v", wRes, err)
	}
	if gotWrite.Port != "COM5" || gotWrite.Data != "help" || gotWrite.LineEnding != "crlf" {
		t.Fatalf("unexpected write input: %+v", gotWrite)
	}

	rRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "serial_monitor_reset",
		Arguments: map[string]any{
			"port":     "COM5",
			"mode":     "esp32",
			"pulse_ms": 120,
		},
	})
	if err != nil || rRes.IsError {
		t.Fatalf("serial_monitor_reset failed: res=%+v err=%v", rRes, err)
	}
	if gotReset.Port != "COM5" || gotReset.Mode != "esp32" || gotReset.PulseMS != 120 {
		t.Fatalf("unexpected reset input: %+v", gotReset)
	}

	readRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "serial_monitor_read",
		Arguments: map[string]any{
			"port":          "COM5",
			"since":         1,
			"limit":         50,
			"wait_ms":       1500,
			"until_pattern": "^READY$",
		},
	})
	if err != nil || readRes.IsError {
		t.Fatalf("serial_monitor_read failed: res=%+v err=%v", readRes, err)
	}
	if gotRead.Port != "COM5" || gotRead.Since != 1 || gotRead.Limit != 50 || gotRead.WaitMS != 1500 || gotRead.UntilPattern != "^READY$" {
		t.Fatalf("unexpected read input: %+v", gotRead)
	}
}
