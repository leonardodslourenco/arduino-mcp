package arduino_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/execx"
	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/fsguard"
)

type fakeRunner struct {
	calls []execx.CommandSpec
	fn    func(ctx context.Context, spec execx.CommandSpec) (execx.CommandResult, error)
}

func (f *fakeRunner) Run(ctx context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
	f.calls = append(f.calls, spec)
	if f.fn == nil {
		return execx.CommandResult{}, nil
	}
	return f.fn(ctx, spec)
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "arduino_cli", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read fixture %s: %v", name, err)
	}
	return data
}

func testPortForOS() string {
	if runtime.GOOS == "windows" {
		return "COM5"
	}
	return "/dev/ttyUSB0"
}

func newTestAdapter(t *testing.T, fn func(context.Context, execx.CommandSpec) (execx.CommandResult, error)) (*arduino.CLIAdapter, *fakeRunner, *fsguard.WorkspaceGuard, string) {
	t.Helper()
	ws := t.TempDir()
	sketchDir := filepath.Join(ws, "blink")
	if err := os.MkdirAll(sketchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sketchDir, "blink.ino"), []byte("void setup(){}\nvoid loop(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard, err := fsguard.NewWorkspaceGuard(ws)
	if err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{fn: fn}
	adapter := arduino.NewCLIAdapter(fr, guard, "", nil)
	return adapter, fr, guard, sketchDir
}

func TestCLIAdapter_VersionAndTruncation(t *testing.T) {
	fixture := readFixture(t, "version.json")
	adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: fixture, ExitCode: 0}, nil
	})

	info, err := adapter.Version(context.Background())
	if err != nil {
		t.Fatalf("Version failed: %v", err)
	}
	if info.Application != "arduino-cli" || info.VersionString != "1.1.1" || info.Commit != "a1b2c3d4" {
		t.Fatalf("unexpected VersionInfo: %+v", info)
	}
	if len(fr.calls) != 1 || fr.calls[0].Binary != "arduino-cli" || !reflect.DeepEqual(fr.calls[0].Args, []string{"version", "--json"}) {
		t.Fatalf("unexpected command call: %+v", fr.calls)
	}

	// Truncated stdout MUST return ErrOutputTruncated BEFORE json.Unmarshal.
	truncAdapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: []byte(`{"VersionString":`), StdoutTruncated: true}, nil
	})
	if _, err := truncAdapter.Version(context.Background()); !domain.IsCode(err, domain.ErrOutputTruncated) {
		t.Fatalf("truncated Version error = %v, want ErrOutputTruncated", err)
	}
}

func TestCLIAdapter_ConfigDumpAndLegacyV0Detection(t *testing.T) {
	v1 := readFixture(t, "config_dump.json")
	adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: v1}, nil
	})

	cfg, err := adapter.ConfigDump(context.Background())
	if err != nil {
		t.Fatalf("ConfigDump failed: %v", err)
	}
	if cfg.DataDir != `C:\Users\dev\AppData\Local\Arduino15` {
		t.Fatalf("DataDir = %q", cfg.DataDir)
	}
	if cfg.UserDir != `C:\Users\dev\Documents\Arduino` {
		t.Fatalf("UserDir = %q", cfg.UserDir)
	}
	if !reflect.DeepEqual(fr.calls[0].Args, []string{"config", "dump", "--json"}) {
		t.Fatalf("unexpected args: %v", fr.calls[0].Args)
	}

	v0 := readFixture(t, "config_dump_v0.json")
	v0Adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: v0}, nil
	})
	_, err = v0Adapter.ConfigDump(context.Background())
	if !domain.IsCode(err, domain.ErrParseJSON) {
		t.Fatalf("v0 ConfigDump error = %v, want ErrParseJSON", err)
	}
	docErr, _ := domain.AsDoctorError(err)
	if !strings.Contains(docErr.Hint, "1.0") {
		t.Fatalf("expected upgrade hint mentioning 1.0, got %q", docErr.Hint)
	}
}

func TestCLIAdapter_BoardListAndLegacyV0Detection(t *testing.T) {
	v1 := readFixture(t, "board_list.json")
	adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: v1}, nil
	})

	ports, err := adapter.BoardList(context.Background())
	if err != nil {
		t.Fatalf("BoardList failed: %v", err)
	}
	if len(ports) != 2 {
		t.Fatalf("len(ports) = %d, want 2", len(ports))
	}
	if ports[0].Address != "COM5" || len(ports[0].MatchingBoards) != 1 || ports[0].MatchingBoards[0].FQBN != "esp32:esp32:esp32s3" {
		t.Fatalf("unexpected port[0]: %+v", ports[0])
	}
	if ports[0].Properties["vid"] != "0x303A" {
		t.Fatalf("unexpected port[0] properties: %+v", ports[0].Properties)
	}
	if !reflect.DeepEqual(fr.calls[0].Args, []string{"board", "list", "--json"}) {
		t.Fatalf("unexpected args: %v", fr.calls[0].Args)
	}

	v0 := readFixture(t, "board_list_v0.json")
	v0Adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: v0}, nil
	})
	_, err = v0Adapter.BoardList(context.Background())
	if !domain.IsCode(err, domain.ErrParseJSON) {
		t.Fatalf("v0 BoardList error = %v, want ErrParseJSON", err)
	}
	docErr, _ := domain.AsDoctorError(err)
	if !strings.Contains(docErr.Hint, "1.0") {
		t.Fatalf("expected upgrade hint mentioning 1.0, got %q", docErr.Hint)
	}
}

func TestCLIAdapter_CompileSuccessFailureAndPreValidation(t *testing.T) {
	compileOK := readFixture(t, "compile_esp32.json")
	adapter, fr, guard, sketchDir := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: compileOK, Duration: 2 * time.Second}, nil
	})

	// Pre-validation must reject invalid inputs BEFORE invoking runner.
	if _, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: sketchDir,
		FQBN:      "-bad:fqbn:injection",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("invalid FQBN error = %v, want ErrValidation", err)
	}
	if _, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: "../outside",
		FQBN:      "esp32:esp32:esp32s3",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("escaped sketch error = %v, want ErrWorkspaceEscape", err)
	}
	if _, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: sketchDir,
		FQBN:      "esp32:esp32:esp32s3",
		Warnings:  "bogus",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("invalid warnings error = %v, want ErrValidation", err)
	}
	if len(fr.calls) != 0 {
		t.Fatalf("runner should not have been called for invalid requests; got %d calls", len(fr.calls))
	}

	// Happy path with empty BuildPath -> creates default managed build directory inside workspace.
	res, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: sketchDir,
		FQBN:      "esp32:esp32:esp32s3",
		Warnings:  "all",
		Clean:     true,
	})
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	if !res.Success || len(res.Sections) != 2 || res.Sections[0].Size != 274821 || res.Sections[1].MaxSize != 327680 {
		t.Fatalf("unexpected CompileResult: %+v", res)
	}
	if res.BuildProperties["build.arch"] != "ESP32" {
		t.Fatalf("unexpected BuildProperties: %+v", res.BuildProperties)
	}
	if !strings.Contains(res.CompilerPath, "esp-x32") {
		t.Fatalf("expected CompilerPath from build_properties, got %q", res.CompilerPath)
	}

	wantDefaultBuild, err := fsguard.DefaultBuildPath(guard, sketchDir)
	if err != nil {
		t.Fatal(err)
	}
	if fi, statErr := os.Stat(wantDefaultBuild); statErr != nil || !fi.IsDir() {
		t.Fatalf("expected default build directory to be created at %q", wantDefaultBuild)
	}
	joinedArgs := strings.Join(fr.calls[0].Args, " ")
	if !strings.Contains(joinedArgs, "--build-path "+wantDefaultBuild) || !strings.Contains(joinedArgs, "--json") {
		t.Fatalf("unexpected compile args: %v", fr.calls[0].Args)
	}

	// Compile failure preserves compiler_err in ErrCompileFailed details.
	compileFail := readFixture(t, "compile_fail.json")
	failAdapter, _, _, failSketch := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: compileFail, ExitCode: 1}, nil
	})
	_, err = failAdapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: failSketch,
		FQBN:      "esp32:esp32:esp32s3",
	})
	if !domain.IsCode(err, domain.ErrCompileFailed) {
		t.Fatalf("compile fail error = %v, want ErrCompileFailed", err)
	}
	docErr, _ := domain.AsDoctorError(err)
	if errStr, _ := docErr.Details["compiler_err"].(string); !strings.Contains(errStr, "Serial1_typo") {
		t.Fatalf("expected compiler_err details, got %+v", docErr.Details)
	}
}

func TestCLIAdapter_UploadSuccessWinError5AndGenericFailure(t *testing.T) {
	port := testPortForOS()

	// Happy path
	uploadOK := readFixture(t, "upload_ok.json")
	adapter, fr, _, sketchDir := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: uploadOK, ExitCode: 0}, nil
	})

	// Pre-validation checks
	if _, err := adapter.Upload(context.Background(), arduino.UploadRequest{
		SketchDir: sketchDir,
		FQBN:      "esp32:esp32:esp32s3",
		Port:      "BAD_PORT;calc",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("invalid port error = %v, want ErrValidation", err)
	}
	if _, err := adapter.Upload(context.Background(), arduino.UploadRequest{
		FQBN: "esp32:esp32:esp32s3",
		Port: port,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("missing sketch and input dir error = %v, want ErrValidation", err)
	}
	if len(fr.calls) != 0 {
		t.Fatalf("runner must not be called on invalid upload args")
	}

	buildDir := filepath.Join(filepath.Dir(sketchDir), "build-out")
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := adapter.Upload(context.Background(), arduino.UploadRequest{
		InputDir: buildDir,
		FQBN:     "esp32:esp32:esp32s3",
		Port:     port,
		Verify:   true,
	})
	if err != nil {
		t.Fatalf("Upload failed: %v", err)
	}
	if !res.Success || res.UpdatedUploadPort != "COM8" || !strings.Contains(res.Stdout, "Hard resetting") {
		t.Fatalf("unexpected UploadResult: %+v", res)
	}

	// WinError 5 / Access is denied -> ErrPortAccessDenied
	winErr5 := readFixture(t, "upload_winerror5.json")
	lockAdapter, _, _, lockSketch := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: winErr5, ExitCode: 1}, nil
	})
	_, err = lockAdapter.Upload(context.Background(), arduino.UploadRequest{
		SketchDir: lockSketch,
		FQBN:      "esp32:esp32:esp32s3",
		Port:      port,
	})
	if !domain.IsCode(err, domain.ErrPortAccessDenied) {
		t.Fatalf("WinError 5 error = %v, want ErrPortAccessDenied", err)
	}
	docErr, _ := domain.AsDoctorError(err)
	if docErr.Hint == "" {
		t.Fatalf("expected actionable hint on ErrPortAccessDenied")
	}

	// Generic upload error (not access denied) -> ErrUploadFailed
	genAdapter, _, _, genSketch := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{
			Stdout:   []byte(`{"error":"Failed uploading","stderr":"A fatal error occurred: Failed to connect to ESP32: Timed out waiting for packet header"}`),
			ExitCode: 2,
		}, nil
	})
	_, err = genAdapter.Upload(context.Background(), arduino.UploadRequest{
		SketchDir: genSketch,
		FQBN:      "esp32:esp32:esp32s3",
		Port:      port,
	})
	if !domain.IsCode(err, domain.ErrUploadFailed) {
		t.Fatalf("generic upload error = %v, want ErrUploadFailed", err)
	}

	// Unix-style Resource busy / Permission denied -> ErrPortAccessDenied
	busyAdapter, _, _, busySketch := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{
			Stderr:   []byte("serial.serialutil.SerialException: [Errno 16] Resource busy: '/dev/ttyUSB0'"),
			ExitCode: 1,
		}, nil
	})
	if _, err := busyAdapter.Upload(context.Background(), arduino.UploadRequest{
		SketchDir: busySketch,
		FQBN:      "esp32:esp32:esp32s3",
		Port:      port,
	}); !domain.IsCode(err, domain.ErrPortAccessDenied) {
		t.Fatalf("Resource busy upload error = %v, want ErrPortAccessDenied", err)
	}

	// Workspace escape on Upload.InputDir and Compile.BuildPath
	if _, err := adapter.Upload(context.Background(), arduino.UploadRequest{
		InputDir: "../escape-dir",
		FQBN:     "esp32:esp32:esp32s3",
		Port:     port,
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("escaped InputDir error = %v, want ErrWorkspaceEscape", err)
	}
	if _, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: sketchDir,
		BuildPath: "../escape-build",
		FQBN:      "esp32:esp32:esp32s3",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("escaped BuildPath error = %v, want ErrWorkspaceEscape", err)
	}

	// Pre-unmarshal truncation checks on Compile and Upload
	truncAdapter, _, _, truncSketch := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{
			Stdout:          []byte(`{"success":true,"compiler_out":"truncated`),
			StdoutTruncated: true,
			ExitCode:        0,
		}, nil
	})
	if _, err := truncAdapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: truncSketch,
		FQBN:      "esp32:esp32:esp32s3",
	}); !domain.IsCode(err, domain.ErrOutputTruncated) {
		t.Fatalf("truncated Compile error = %v, want ErrOutputTruncated", err)
	}
	if _, err := truncAdapter.Upload(context.Background(), arduino.UploadRequest{
		SketchDir: truncSketch,
		FQBN:      "esp32:esp32:esp32s3",
		Port:      port,
	}); !domain.IsCode(err, domain.ErrOutputTruncated) {
		t.Fatalf("truncated Upload error = %v, want ErrOutputTruncated", err)
	}
}

func TestCLIAdapter_RootSketchDirAllowedWhileBuildPathRootRejected(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "root_sketch")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "root_sketch.ino"), []byte("void setup(){}\nvoid loop(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard, err := fsguard.NewWorkspaceGuard(ws)
	if err != nil {
		t.Fatal(err)
	}

	compileOK := readFixture(t, "compile_esp32.json")
	uploadOK := readFixture(t, "upload_ok.json")
	fr := &fakeRunner{
		fn: func(_ context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
			if len(spec.Args) > 0 && spec.Args[0] == "upload" {
				return execx.CommandResult{Stdout: uploadOK, ExitCode: 0}, nil
			}
			return execx.CommandResult{Stdout: compileOK, ExitCode: 0}, nil
		},
	}
	adapter := arduino.NewCLIAdapter(fr, guard, "", nil)
	port := testPortForOS()

	// Compile with SketchDir "." (workspace root) succeeds and uses default managed build path.
	resDot, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: ".",
		FQBN:      "esp32:esp32:esp32s3",
	})
	if err != nil {
		t.Fatalf("Compile(SketchDir='.') failed: %v", err)
	}
	wantBuild, err := fsguard.DefaultBuildPath(guard, guard.Root())
	if err != nil {
		t.Fatal(err)
	}
	if resDot.SketchDir != guard.Root() || resDot.BuildPath != wantBuild {
		t.Fatalf("Compile(SketchDir='.') got sketch=%q build=%q, want sketch=%q build=%q",
			resDot.SketchDir, resDot.BuildPath, guard.Root(), wantBuild)
	}

	// Compile with explicit absolute workspace root as SketchDir also succeeds.
	resAbs, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: guard.Root(),
		FQBN:      "esp32:esp32:esp32s3",
	})
	if err != nil {
		t.Fatalf("Compile(SketchDir=root) failed: %v", err)
	}
	if resAbs.SketchDir != guard.Root() {
		t.Fatalf("Compile(SketchDir=root) got sketch=%q, want %q", resAbs.SketchDir, guard.Root())
	}

	// BuildPath resolving to workspace root MUST still be rejected (protects --clean).
	if _, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: ".",
		BuildPath: ".",
		FQBN:      "esp32:esp32:esp32s3",
		Clean:     true,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("Compile(BuildPath='.') error = %v, want ErrValidation", err)
	}

	// Upload with SketchDir "." and absolute workspace root both succeed.
	if _, err := adapter.Upload(context.Background(), arduino.UploadRequest{
		SketchDir: ".",
		FQBN:      "esp32:esp32:esp32s3",
		Port:      port,
	}); err != nil {
		t.Fatalf("Upload(SketchDir='.') failed: %v", err)
	}
	if _, err := adapter.Upload(context.Background(), arduino.UploadRequest{
		SketchDir: guard.Root(),
		FQBN:      "esp32:esp32:esp32s3",
		Port:      port,
	}); err != nil {
		t.Fatalf("Upload(SketchDir=root) failed: %v", err)
	}
}
