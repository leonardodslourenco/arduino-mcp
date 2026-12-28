package arduino_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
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

type fakeStreamingRunner struct {
	calls       []execx.CommandSpec
	streamCalls int
	fn          func(ctx context.Context, spec execx.CommandSpec, consume func(io.Reader) error) (execx.CommandResult, error)
}

func (f *fakeStreamingRunner) Run(_ context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
	f.calls = append(f.calls, spec)
	return execx.CommandResult{}, errors.New("unexpected buffered Run call on streaming runner")
}

func (f *fakeStreamingRunner) RunStream(ctx context.Context, spec execx.CommandSpec, consume func(io.Reader) error) (execx.CommandResult, error) {
	f.calls = append(f.calls, spec)
	f.streamCalls++
	if f.fn == nil {
		return execx.CommandResult{}, nil
	}
	return f.fn(ctx, spec, consume)
}

func newStreamingTestAdapter(t *testing.T, fn func(context.Context, execx.CommandSpec, func(io.Reader) error) (execx.CommandResult, error)) (*arduino.CLIAdapter, *fakeStreamingRunner) {
	t.Helper()
	ws := t.TempDir()
	guard, err := fsguard.NewWorkspaceGuard(ws)
	if err != nil {
		t.Fatal(err)
	}
	sr := &fakeStreamingRunner{fn: fn}
	return arduino.NewCLIAdapter(sr, guard, "", nil), sr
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
	if len(fr.calls) != 1 || !reflect.DeepEqual(fr.calls[0].Args, []string{"config", "dump", "--json"}) {
		t.Fatalf("expected exactly 1 config dump call, got: %+v", fr.calls)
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

func TestCLIAdapter_ConfigDumpFallbackToConfigGet(t *testing.T) {
	t.Run("empty config object falls back to config get directories", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
			if reflect.DeepEqual(spec.Args, []string{"config", "dump", "--json"}) {
				return execx.CommandResult{Stdout: []byte(`{"config": {}}`), ExitCode: 0}, nil
			}
			if reflect.DeepEqual(spec.Args, []string{"config", "get", "directories", "--json"}) {
				return execx.CommandResult{
					Stdout:   []byte(`{"data":"C:\\Users\\dev\\AppData\\Local\\Arduino15","downloads":"","user":"C:\\Users\\dev\\Documents\\Arduino"}`),
					ExitCode: 0,
				}, nil
			}
			t.Fatalf("unexpected command args: %v", spec.Args)
			return execx.CommandResult{}, nil
		})

		cfg, err := adapter.ConfigDump(context.Background())
		if err != nil {
			t.Fatalf("ConfigDump failed: %v", err)
		}
		if cfg.DataDir != `C:\Users\dev\AppData\Local\Arduino15` {
			t.Fatalf("DataDir = %q, want %q", cfg.DataDir, `C:\Users\dev\AppData\Local\Arduino15`)
		}
		if cfg.UserDir != `C:\Users\dev\Documents\Arduino` {
			t.Fatalf("UserDir = %q, want %q", cfg.UserDir, `C:\Users\dev\Documents\Arduino`)
		}
		if len(fr.calls) != 2 {
			t.Fatalf("expected 2 runner calls, got %d: %+v", len(fr.calls), fr.calls)
		}
		if !reflect.DeepEqual(fr.calls[1].Args, []string{"config", "get", "directories", "--json"}) {
			t.Fatalf("unexpected second call args: %v", fr.calls[1].Args)
		}
	})

	t.Run("partial config dump preserves non-empty fields while filling empty ones", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
			if reflect.DeepEqual(spec.Args, []string{"config", "dump", "--json"}) {
				return execx.CommandResult{
					Stdout:   []byte(`{"config":{"directories":{"downloads":"C:\\custom\\downloads"}}}`),
					ExitCode: 0,
				}, nil
			}
			if reflect.DeepEqual(spec.Args, []string{"config", "get", "directories", "--json"}) {
				return execx.CommandResult{
					Stdout:   []byte(`{"data":"C:\\Users\\dev\\AppData\\Local\\Arduino15","downloads":"C:\\default\\downloads","user":"C:\\Users\\dev\\Documents\\Arduino"}`),
					ExitCode: 0,
				}, nil
			}
			t.Fatalf("unexpected command args: %v", spec.Args)
			return execx.CommandResult{}, nil
		})

		cfg, err := adapter.ConfigDump(context.Background())
		if err != nil {
			t.Fatalf("ConfigDump failed: %v", err)
		}
		if cfg.DataDir != `C:\Users\dev\AppData\Local\Arduino15` {
			t.Fatalf("DataDir = %q, want %q", cfg.DataDir, `C:\Users\dev\AppData\Local\Arduino15`)
		}
		if cfg.DownloadsDir != `C:\custom\downloads` {
			t.Fatalf("DownloadsDir = %q, want explicit dump value %q", cfg.DownloadsDir, `C:\custom\downloads`)
		}
		if cfg.UserDir != `C:\Users\dev\Documents\Arduino` {
			t.Fatalf("UserDir = %q, want %q", cfg.UserDir, `C:\Users\dev\Documents\Arduino`)
		}
	})

	t.Run("truncated stdout on config get directories returns ErrOutputTruncated", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
			if reflect.DeepEqual(spec.Args, []string{"config", "dump", "--json"}) {
				return execx.CommandResult{Stdout: []byte(`{"config":{}}`), ExitCode: 0}, nil
			}
			return execx.CommandResult{
				Stdout:          []byte(`{"data":"C:\\Users\\dev`),
				StdoutTruncated: true,
				ExitCode:        0,
			}, nil
		})

		if _, err := adapter.ConfigDump(context.Background()); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("truncated config get error = %v, want ErrOutputTruncated", err)
		}
	})

	t.Run("corrupt JSON with exit code 0 on config get directories returns ErrParseJSON", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
			if reflect.DeepEqual(spec.Args, []string{"config", "dump", "--json"}) {
				return execx.CommandResult{Stdout: []byte(`{"config":{}}`), ExitCode: 0}, nil
			}
			return execx.CommandResult{
				Stdout:   []byte(`{not-valid-json`),
				ExitCode: 0,
			}, nil
		})

		if _, err := adapter.ConfigDump(context.Background()); !domain.IsCode(err, domain.ErrParseJSON) {
			t.Fatalf("corrupt config get JSON error = %v, want ErrParseJSON", err)
		}
	})

	t.Run("non-zero exit code on config get directories degrades gracefully", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
			if reflect.DeepEqual(spec.Args, []string{"config", "dump", "--json"}) {
				return execx.CommandResult{
					Stdout:   []byte(`{"config":{"directories":{"downloads":"C:\\custom\\downloads"}}}`),
					ExitCode: 0,
				}, nil
			}
			return execx.CommandResult{
				Stderr:   []byte(`Error: unknown command "get" for "arduino-cli config"`),
				ExitCode: 1,
			}, nil
		})

		cfg, err := adapter.ConfigDump(context.Background())
		if err != nil {
			t.Fatalf("ConfigDump failed on non-zero config get exit: %v", err)
		}
		if cfg.DataDir != "" || cfg.UserDir != "" || cfg.DownloadsDir != `C:\custom\downloads` {
			t.Fatalf("unexpected degraded ConfigDumpResult: %+v", cfg)
		}
	})

	t.Run("runner error on config get directories propagates", func(t *testing.T) {
		wantErr := domain.NewError(domain.ErrTimeout, "arduino-cli config get timed out", "Retry the command.")
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
			if reflect.DeepEqual(spec.Args, []string{"config", "dump", "--json"}) {
				return execx.CommandResult{Stdout: []byte(`{"config":{}}`), ExitCode: 0}, nil
			}
			return execx.CommandResult{}, wantErr
		})

		_, err := adapter.ConfigDump(context.Background())
		if !errors.Is(err, wantErr) || !domain.IsCode(err, domain.ErrTimeout) {
			t.Fatalf("runner error = %v, want %v (ErrTimeout)", err, wantErr)
		}
	})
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

func TestCLIAdapter_BuildPathSafetyAndBoundedErrorDetails(t *testing.T) {
	adapter, _, ws, sketchDir := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
		return execx.CommandResult{Stdout: []byte(`{"success":true}`), ExitCode: 0}, nil
	})

	// 1. build_path == sketch_path rejected.
	if _, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: sketchDir,
		BuildPath: sketchDir,
		FQBN:      "esp32:esp32:esp32s3",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("build_path == sketch_path err = %v, want ErrValidation", err)
	}

	// 2. build_path ancestor of sketch_path rejected.
	nestedSketch := filepath.Join(sketchDir, "sub")
	if err := os.MkdirAll(nestedSketch, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: nestedSketch,
		BuildPath: sketchDir,
		FQBN:      "esp32:esp32:esp32s3",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("build_path ancestor of sketch err = %v, want ErrValidation", err)
	}

	// 3. build_path inside .git rejected.
	if _, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: sketchDir,
		BuildPath: filepath.Join(ws.Root(), ".git", "build"),
		FQBN:      "esp32:esp32:esp32s3",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("build_path inside .git err = %v, want ErrValidation", err)
	}

	// 4. build_path pointing to an existing regular file rejected.
	regFile := filepath.Join(ws.Root(), "not-a-dir.txt")
	if err := os.WriteFile(regFile, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: sketchDir,
		BuildPath: regFile,
		FQBN:      "esp32:esp32:esp32s3",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("build_path regular file err = %v, want ErrValidation", err)
	}

	// 5. Oversized compile & upload error details bounded to 64 KiB preserving head and tail.
	hugeErr := "HEAD_MARKER:" + strings.Repeat("E", 80*1024) + ":TAIL_MARKER"
	failAdapter, _, _, failSketch := newTestAdapter(t, func(_ context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
		if len(spec.Args) > 0 && spec.Args[0] == "upload" {
			return execx.CommandResult{
				Stdout:   []byte(`{"error":"upload boom","stderr":"` + hugeErr + `"}`),
				ExitCode: 1,
			}, nil
		}
		return execx.CommandResult{
			Stdout:   []byte(`{"success":false,"error":"compile boom","compiler_err":"` + hugeErr + `"}`),
			Stderr:   []byte(hugeErr),
			ExitCode: 1,
		}, nil
	})
	_, cErr := failAdapter.Compile(context.Background(), arduino.CompileRequest{
		SketchDir: failSketch,
		FQBN:      "esp32:esp32:esp32s3",
	})
	docC, ok := domain.AsDoctorError(cErr)
	if !ok {
		t.Fatalf("expected DoctorError from failed Compile, got %v", cErr)
	}
	compErr, _ := docC.Details["compiler_err"].(string)
	if len(compErr) > 64*1024 || !strings.HasPrefix(compErr, "HEAD_MARKER:") || !strings.HasSuffix(compErr, ":TAIL_MARKER") || !strings.Contains(compErr, "[truncated ") {
		t.Fatalf("compiler_err not head+tail bounded: len=%d", len(compErr))
	}
	if trunc, _ := docC.Details["compiler_err_details_truncated"].(bool); !trunc {
		t.Fatalf("expected compiler_err_details_truncated=true, details=%v", docC.Details)
	}
	if trunc, _ := docC.Details["stderr_details_truncated"].(bool); !trunc {
		t.Fatalf("expected stderr_details_truncated=true")
	}

	_, uErr := failAdapter.Upload(context.Background(), arduino.UploadRequest{
		SketchDir: failSketch,
		FQBN:      "esp32:esp32:esp32s3",
		Port:      testPortForOS(),
	})
	docU, ok := domain.AsDoctorError(uErr)
	if !ok {
		t.Fatalf("expected DoctorError from failed Upload, got %v", uErr)
	}
	upStderr, _ := docU.Details["stderr"].(string)
	if len(upStderr) > 64*1024 || !strings.HasPrefix(upStderr, "HEAD_MARKER:") || !strings.HasSuffix(upStderr, ":TAIL_MARKER") || !strings.Contains(upStderr, "[truncated ") {
		t.Fatalf("upload stderr not head+tail bounded: len=%d", len(upStderr))
	}
	if trunc, _ := docU.Details["stderr_details_truncated"].(bool); !trunc {
		t.Fatalf("expected upload stderr_details_truncated=true")
	}
}

func TestCLIAdapter_CoreList(t *testing.T) {
	t.Run("parses v1 platforms sorted by ID and extracts release names", func(t *testing.T) {
		fixture := readFixture(t, "core_list.json")
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: fixture, ExitCode: 0}, nil
		})

		cores, err := adapter.CoreList(context.Background())
		if err != nil {
			t.Fatalf("CoreList failed: %v", err)
		}
		if len(fr.calls) != 1 || !reflect.DeepEqual(fr.calls[0].Args, []string{"core", "list", "--json"}) {
			t.Fatalf("unexpected command call: %+v", fr.calls)
		}
		if fr.calls[0].MaxStdoutBytes != 4*1024*1024 {
			t.Fatalf("MaxStdoutBytes = %d, want 4 MiB", fr.calls[0].MaxStdoutBytes)
		}
		if len(cores) != 2 {
			t.Fatalf("len(cores) = %d, want 2", len(cores))
		}
		if cores[0].ID != "arduino:avr" || cores[0].Name != "Arduino AVR Boards" || cores[0].InstalledVersion != "1.8.6" || cores[0].Maintainer != "Arduino" {
			t.Fatalf("unexpected cores[0]: %+v", cores[0])
		}
		if cores[1].ID != "esp32:esp32" || cores[1].Name != "esp32" || cores[1].InstalledVersion != "3.1.1" || cores[1].LatestVersion != "3.2.0" {
			t.Fatalf("unexpected cores[1]: %+v", cores[1])
		}
	})

	t.Run("name fallback order: installed_version -> latest_version -> sorted release -> top-level", func(t *testing.T) {
		payload := []byte(`{
			"platforms": [
				{
					"id": "b:latest",
					"installed_version": "0.9.0",
					"latest_version": "1.0.0",
					"name": "Top Level",
					"releases": {
						"0.9.0": {"name": ""},
						"1.0.0": {"name": "Latest Release Name"}
					}
				},
				{
					"id": "a:sorted",
					"installed_version": "0.1.0",
					"latest_version": "0.2.0",
					"name": "Top Level",
					"releases": {
						"2.0.0": {"name": "Second"},
						"1.0.0": {"name": "First"}
					}
				},
				{
					"id": "c:top",
					"installed_version": "1.0.0",
					"name": "Fallback Top Name"
				}
			]
		}`)
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: payload, ExitCode: 0}, nil
		})

		cores, err := adapter.CoreList(context.Background())
		if err != nil {
			t.Fatalf("CoreList failed: %v", err)
		}
		if len(cores) != 3 {
			t.Fatalf("len(cores) = %d, want 3", len(cores))
		}
		if cores[0].ID != "a:sorted" || cores[0].Name != "First" {
			t.Errorf("cores[0] = %+v, want a:sorted / First", cores[0])
		}
		if cores[1].ID != "b:latest" || cores[1].Name != "Latest Release Name" {
			t.Errorf("cores[1] = %+v, want b:latest / Latest Release Name", cores[1])
		}
		if cores[2].ID != "c:top" || cores[2].Name != "Fallback Top Name" {
			t.Errorf("cores[2] = %+v, want c:top / Fallback Top Name", cores[2])
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty object", `{}`},
		{"null platforms", `{"platforms": null}`},
		{"empty platforms", `{"platforms": []}`},
	} {
		t.Run("accepts "+tc.name+" as empty slice", func(t *testing.T) {
			adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
				return execx.CommandResult{Stdout: []byte(tc.body), ExitCode: 0}, nil
			})
			cores, err := adapter.CoreList(context.Background())
			if err != nil {
				t.Fatalf("CoreList(%s) error = %v", tc.name, err)
			}
			if cores == nil || len(cores) != 0 {
				t.Fatalf("CoreList(%s) = %#v, want non-nil empty slice", tc.name, cores)
			}
		})
	}

	t.Run("rejects legacy v0 top-level array", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: []byte(`[{"id":"arduino:avr"}]`), ExitCode: 0}, nil
		})
		_, err := adapter.CoreList(context.Background())
		if !domain.IsCode(err, domain.ErrParseJSON) {
			t.Fatalf("v0 CoreList error = %v, want ErrParseJSON", err)
		}
	})

	t.Run("returns ErrInternal on non-zero exit", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stderr: []byte("boom"), ExitCode: 1}, nil
		})
		if _, err := adapter.CoreList(context.Background()); !domain.IsCode(err, domain.ErrInternal) {
			t.Fatalf("non-zero exit error = %v, want ErrInternal", err)
		}
	})

	t.Run("returns ErrOutputTruncated on truncated stdout", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: []byte(`{"platforms":[`), StdoutTruncated: true}, nil
		})
		if _, err := adapter.CoreList(context.Background()); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("truncated CoreList error = %v, want ErrOutputTruncated", err)
		}
	})

	t.Run("returns ErrParseJSON on invalid JSON", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: []byte(`{invalid`), ExitCode: 0}, nil
		})
		if _, err := adapter.CoreList(context.Background()); !domain.IsCode(err, domain.ErrParseJSON) {
			t.Fatalf("invalid JSON error = %v, want ErrParseJSON", err)
		}
	})
}

func TestCLIAdapter_CompileTypedErrorClassification(t *testing.T) {
	t.Run("core not installed from JSON error with captured core ID", func(t *testing.T) {
		adapter, _, _, sketchDir := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{
				ExitCode: 1,
				Stdout:   []byte(`{"success":false,"error":"Error resolving FQBN: platform 'esp32:esp32' not found"}`),
			}, nil
		})
		_, err := adapter.Compile(context.Background(), arduino.CompileRequest{
			SketchDir: sketchDir,
			FQBN:      "esp32:esp32:esp32s3",
		})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrCoreNotInstalled {
			t.Fatalf("err = %v, want %s", err, domain.ErrCoreNotInstalled)
		}
		if docErr.Details["missing_core"] != "esp32:esp32" {
			t.Fatalf("missing_core = %v, want esp32:esp32", docErr.Details["missing_core"])
		}
		if !strings.Contains(docErr.Hint, "arduino-cli core update-index && arduino-cli core install esp32:esp32") {
			t.Fatalf("unexpected hint: %q", docErr.Hint)
		}
	})

	t.Run("core not installed from non-JSON stderr deriving core ID from FQBN", func(t *testing.T) {
		adapter, _, _, sketchDir := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{
				ExitCode: 1,
				Stdout:   []byte("not json"),
				Stderr:   []byte("Platform not installed"),
			}, nil
		})
		_, err := adapter.Compile(context.Background(), arduino.CompileRequest{
			SketchDir: sketchDir,
			FQBN:      "arduino:avr:uno",
		})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrCoreNotInstalled {
			t.Fatalf("err = %v, want %s", err, domain.ErrCoreNotInstalled)
		}
		if docErr.Details["missing_core"] != "arduino:avr" {
			t.Fatalf("missing_core = %v, want arduino:avr", docErr.Details["missing_core"])
		}
		if !strings.Contains(docErr.Hint, "arduino-cli core install arduino:avr") {
			t.Fatalf("unexpected hint: %q", docErr.Hint)
		}
	})

	t.Run("library missing from GCC fatal error in JSON compiler_err", func(t *testing.T) {
		adapter, _, _, sketchDir := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{
				ExitCode: 1,
				Stdout:   []byte(`{"success":false,"error":"exit status 1","compiler_err":"sketch.ino:1:10: fatal error: drivers/Adafruit_SSD1306.h: No such file or directory\ncompilation terminated."}`),
			}, nil
		})
		_, err := adapter.Compile(context.Background(), arduino.CompileRequest{
			SketchDir: sketchDir,
			FQBN:      "esp32:esp32:esp32",
		})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrLibraryMissing {
			t.Fatalf("err = %v, want %s", err, domain.ErrLibraryMissing)
		}
		if docErr.Details["missing_header"] != "drivers/Adafruit_SSD1306.h" {
			t.Fatalf("missing_header = %v, want drivers/Adafruit_SSD1306.h", docErr.Details["missing_header"])
		}
		if !strings.Contains(docErr.Hint, "arduino-cli lib search Adafruit_SSD1306") {
			t.Fatalf("unexpected hint: %q", docErr.Hint)
		}
		if !strings.Contains(docErr.Hint, `Header "drivers/Adafruit_SSD1306.h" was not found.`) {
			t.Fatalf("unexpected hint: %q", docErr.Hint)
		}
	})

	t.Run("library missing from Clang file not found in non-JSON stderr", func(t *testing.T) {
		adapter, _, _, sketchDir := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{
				ExitCode: 1,
				Stdout:   []byte("plain output"),
				Stderr:   []byte(`main.cpp:3:10: error: 'sub\ArduinoJson.hpp' file not found`),
			}, nil
		})
		_, err := adapter.Compile(context.Background(), arduino.CompileRequest{
			SketchDir: sketchDir,
			FQBN:      "esp32:esp32:esp32",
		})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrLibraryMissing {
			t.Fatalf("err = %v, want %s", err, domain.ErrLibraryMissing)
		}
		if docErr.Details["missing_header"] != `sub\ArduinoJson.hpp` {
			t.Fatalf("missing_header = %v, want sub\\ArduinoJson.hpp", docErr.Details["missing_header"])
		}
		if !strings.Contains(docErr.Hint, "arduino-cli lib search ArduinoJson") {
			t.Fatalf("unexpected hint: %q", docErr.Hint)
		}
	})

	t.Run("core not installed takes precedence over library missing", func(t *testing.T) {
		adapter, _, _, sketchDir := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{
				ExitCode: 1,
				Stdout:   []byte(`{"success":false,"error":"platform esp8266:esp8266 is not installed","compiler_err":"fatal error: Foo.h: No such file or directory"}`),
			}, nil
		})
		_, err := adapter.Compile(context.Background(), arduino.CompileRequest{
			SketchDir: sketchDir,
			FQBN:      "esp8266:esp8266:nodemcuv2",
		})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrCoreNotInstalled {
			t.Fatalf("err = %v, want %s", err, domain.ErrCoreNotInstalled)
		}
		if docErr.Details["missing_core"] != "esp8266:esp8266" {
			t.Fatalf("missing_core = %v, want esp8266:esp8266", docErr.Details["missing_core"])
		}
	})

	t.Run("generic compile error falls back to ErrCompileFailed", func(t *testing.T) {
		adapter, _, _, sketchDir := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{
				ExitCode: 1,
				Stdout:   []byte(`{"success":false,"error":"exit status 1","compiler_err":"error: expected ';' before '}' token"}`),
			}, nil
		})
		_, err := adapter.Compile(context.Background(), arduino.CompileRequest{
			SketchDir: sketchDir,
			FQBN:      "esp32:esp32:esp32",
		})
		if !domain.IsCode(err, domain.ErrCompileFailed) {
			t.Fatalf("err = %v, want %s", err, domain.ErrCompileFailed)
		}
	})
}

func assertNoUnsafeFlags(t *testing.T, args []string) {
	t.Helper()
	for _, arg := range args {
		if arg == "--additional-urls" || arg == "--git-url" || arg == "--zip-path" {
			t.Fatalf("disallowed unsafe flag %q found in args %v", arg, args)
		}
	}
}

func TestCLIAdapter_BoardListAll(t *testing.T) {
	fixture := readFixture(t, "board_listall.json")

	t.Run("parses sorted summaries with flags and query", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: fixture, ExitCode: 0}, nil
		})
		boards, err := adapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{
			Query:      "  ESP32  ",
			ShowHidden: true,
		})
		if err != nil {
			t.Fatalf("BoardListAll error = %v", err)
		}
		if len(fr.calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(fr.calls))
		}
		call := fr.calls[0]
		assertNoUnsafeFlags(t, call.Args)
		wantArgs := []string{"board", "listall", "--json", "--show-hidden", "ESP32"}
		if !reflect.DeepEqual(call.Args, wantArgs) {
			t.Fatalf("args = %v, want %v", call.Args, wantArgs)
		}
		if call.MaxStdoutBytes != 128*1024*1024 {
			t.Fatalf("MaxStdoutBytes = %d, want 128 MiB", call.MaxStdoutBytes)
		}
		if len(boards) != 3 {
			t.Fatalf("len(boards) = %d, want 3", len(boards))
		}
		// Sorted by FQBN, then Name.
		if boards[0].FQBN != "arduino:avr:diecimila" || !boards[0].Hidden {
			t.Errorf("boards[0] = %+v, want arduino:avr:diecimila hidden=true", boards[0])
		}
		if boards[1].FQBN != "arduino:avr:uno" || boards[1].PlatformID != "arduino:avr" || boards[1].PlatformVersion != "1.8.6" || boards[1].Maintainer != "Arduino" {
			t.Errorf("boards[1] = %+v", boards[1])
		}
		if boards[2].FQBN != "esp32:esp32:esp32s3" || boards[2].PlatformName != "esp32" {
			t.Errorf("boards[2] = %+v", boards[2])
		}
	})

	t.Run("rejects invalid query before invoking runner", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, nil)
		for _, q := range []string{"-flag", "bad\nquery", strings.Repeat("a", 129)} {
			if _, err := adapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{Query: q}); !domain.IsCode(err, domain.ErrValidation) {
				t.Errorf("BoardListAll(%q) = %v, want ErrValidation", q, err)
			}
		}
		if len(fr.calls) != 0 {
			t.Fatalf("runner must not be called for invalid queries, got %d calls", len(fr.calls))
		}
	})

	t.Run("rejects v0 array and truncated stdout", func(t *testing.T) {
		v0Adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: []byte(`[{"name":"Uno"}]`)}, nil
		})
		if _, err := v0Adapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{}); !domain.IsCode(err, domain.ErrParseJSON) {
			t.Fatalf("v0 BoardListAll error = %v, want ErrParseJSON", err)
		}
		truncAdapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{StdoutTruncated: true}, nil
		})
		if _, err := truncAdapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{}); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("truncated BoardListAll error = %v, want ErrOutputTruncated", err)
		}
	})

	t.Run("handles ESP32-like >10 MiB payload streamed without truncation", func(t *testing.T) {
		const numBoards = 350
		payload := buildSyntheticESP32BoardListAllJSON(numBoards)
		if len(payload) <= 10*1024*1024 {
			t.Fatalf("synthetic payload too small: %d bytes, want > 10 MiB", len(payload))
		}
		adapter, sr := newStreamingTestAdapter(t, func(_ context.Context, spec execx.CommandSpec, consume func(io.Reader) error) (execx.CommandResult, error) {
			if spec.MaxStdoutBytes != 128*1024*1024 {
				t.Errorf("MaxStdoutBytes = %d, want 128 MiB", spec.MaxStdoutBytes)
			}
			if spec.Timeout != 30*time.Second {
				t.Errorf("Timeout = %v, want 30s", spec.Timeout)
			}
			if err := consume(bytes.NewReader(payload)); err != nil {
				return execx.CommandResult{}, err
			}
			return execx.CommandResult{ExitCode: 0}, nil
		})
		boards, err := adapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{})
		if err != nil {
			t.Fatalf("BoardListAll failed on %d-byte ESP32 payload: %v", len(payload), err)
		}
		if sr.streamCalls != 1 {
			t.Fatalf("streamCalls = %d, want 1", sr.streamCalls)
		}
		if len(boards) != numBoards {
			t.Fatalf("len(boards) = %d, want %d", len(boards), numBoards)
		}
		if boards[0].FQBN != "esp32:esp32:esp32_synth_dev_module_000" || boards[numBoards-1].FQBN != "esp32:esp32:esp32_synth_dev_module_349" {
			t.Fatalf("unexpected sort order: first=%q last=%q", boards[0].FQBN, boards[numBoards-1].FQBN)
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{"null boards", `{"boards": null}`},
		{"empty object", `{}`},
		{"unknown extra fields", `{"meta":{"nested":[1,2,3]},"boards":null,"extra":"ignored"}`},
	} {
		t.Run("accepts "+tc.name+" as empty slice", func(t *testing.T) {
			adapter, _ := newStreamingTestAdapter(t, func(_ context.Context, _ execx.CommandSpec, consume func(io.Reader) error) (execx.CommandResult, error) {
				err := consume(strings.NewReader(tc.body))
				return execx.CommandResult{ExitCode: 0}, err
			})
			boards, err := adapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{})
			if err != nil {
				t.Fatalf("BoardListAll(%s) error = %v", tc.name, err)
			}
			if boards == nil || len(boards) != 0 {
				t.Fatalf("BoardListAll(%s) = %#v, want non-nil empty slice", tc.name, boards)
			}
		})
	}

	t.Run("streaming rejects trailing garbage with ErrParseJSON", func(t *testing.T) {
		adapter, _ := newStreamingTestAdapter(t, func(_ context.Context, _ execx.CommandSpec, consume func(io.Reader) error) (execx.CommandResult, error) {
			err := consume(strings.NewReader(`{"boards":[]} garbage`))
			return execx.CommandResult{ExitCode: 0}, err
		})
		if _, err := adapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{}); !domain.IsCode(err, domain.ErrParseJSON) {
			t.Fatalf("trailing garbage error = %v, want ErrParseJSON", err)
		}
	})

	t.Run("streaming non-zero exit returns ErrInternal with stdout/stderr details", func(t *testing.T) {
		adapter, _ := newStreamingTestAdapter(t, func(_ context.Context, _ execx.CommandSpec, consume func(io.Reader) error) (execx.CommandResult, error) {
			_ = consume(strings.NewReader("not-json-error"))
			return execx.CommandResult{
				Stdout:   []byte("not-json-error"),
				Stderr:   []byte("cli stderr boom"),
				ExitCode: 7,
			}, nil
		})
		_, err := adapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrInternal {
			t.Fatalf("non-zero exit error = %v, want ErrInternal", err)
		}
		if docErr.Details["stdout"] != "not-json-error" || docErr.Details["stderr"] != "cli stderr boom" || docErr.Details["exit_code"] != 7 {
			t.Fatalf("unexpected details: %+v", docErr.Details)
		}
	})

	t.Run("streaming rejects truncated stdout with ErrOutputTruncated", func(t *testing.T) {
		adapter, _ := newStreamingTestAdapter(t, func(_ context.Context, _ execx.CommandSpec, consume func(io.Reader) error) (execx.CommandResult, error) {
			_ = consume(strings.NewReader(`{"boards":[`))
			return execx.CommandResult{StdoutTruncated: true}, nil
		})
		if _, err := adapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{}); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("truncated streaming error = %v, want ErrOutputTruncated", err)
		}
	})

	t.Run("streaming rejects more than maxBoardListAllEntries with ErrOutputTruncated", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString(`{"boards":[`)
		for i := 0; i < 20001; i++ {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`{"name":"B","fqbn":"a:b:c"}`)
		}
		sb.WriteString(`]}`)
		body := sb.String()

		adapter, _ := newStreamingTestAdapter(t, func(_ context.Context, _ execx.CommandSpec, consume func(io.Reader) error) (execx.CommandResult, error) {
			err := consume(strings.NewReader(body))
			return execx.CommandResult{ExitCode: 0}, err
		})
		if _, err := adapter.BoardListAll(context.Background(), arduino.BoardListAllRequest{}); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("excess board entries error = %v, want ErrOutputTruncated", err)
		}
	})
}

func buildSyntheticESP32BoardListAllJSON(n int) []byte {
	var releaseBoards bytes.Buffer
	releaseBoards.WriteByte('[')
	for i := 0; i < n; i++ {
		if i > 0 {
			releaseBoards.WriteByte(',')
		}
		fmt.Fprintf(&releaseBoards, `{"name":"ESP32 Synthetic Development Module Variant %03d","fqbn":"esp32:esp32:esp32_synth_dev_module_%03d"}`, i, i)
	}
	releaseBoards.WriteByte(']')
	releaseBoardsJSON := releaseBoards.String()

	var out bytes.Buffer
	out.Grow(n * (len(releaseBoardsJSON) + 256))
	out.WriteString(`{"boards":[`)
	for i := n - 1; i >= 0; i-- {
		if i < n-1 {
			out.WriteByte(',')
		}
		fmt.Fprintf(&out, `{"name":"ESP32 Synthetic Development Module Variant %03d","fqbn":"esp32:esp32:esp32_synth_dev_module_%03d","hidden":false,"platform":{"metadata":{"id":"esp32:esp32","maintainer":"Espressif Systems"},"release":{"name":"esp32","version":"3.1.1","boards":%s}}}`, i, i, releaseBoardsJSON)
	}
	out.WriteString(`]}`)
	return out.Bytes()
}

func TestCLIAdapter_BoardDetails(t *testing.T) {
	fixture := readFixture(t, "board_details_nano.json")

	t.Run("parses details omitting build_properties and tools_dependencies", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: fixture, ExitCode: 0}, nil
		})
		det, err := adapter.BoardDetails(context.Background(), "arduino:avr:nano")
		if err != nil {
			t.Fatalf("BoardDetails error = %v", err)
		}
		wantArgs := []string{"board", "details", "--json", "-b", "arduino:avr:nano"}
		if len(fr.calls) != 1 || !reflect.DeepEqual(fr.calls[0].Args, wantArgs) {
			t.Fatalf("calls = %+v, want args %v", fr.calls, wantArgs)
		}
		assertNoUnsafeFlags(t, fr.calls[0].Args)
		if det.FQBN != "arduino:avr:nano" || det.Name != "Arduino Nano" || det.Version != "1.8.6" || !det.Official {
			t.Fatalf("unexpected details header: %+v", det)
		}
		if det.PackageName != "arduino" || det.PackageMaintainer != "Arduino" || det.PlatformArch != "avr" || det.PlatformName != "Arduino AVR Boards" {
			t.Fatalf("unexpected package/platform: %+v", det)
		}
		if len(det.ConfigOptions) != 1 || len(det.ConfigOptions[0].Values) != 3 || !det.ConfigOptions[0].Values[0].Selected {
			t.Fatalf("unexpected config options: %+v", det.ConfigOptions)
		}
		if len(det.Programmers) != 2 || det.Programmers[0].ID != "avrispmkii" {
			t.Fatalf("unexpected programmers: %+v", det.Programmers)
		}
	})

	t.Run("rejects invalid FQBN", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, nil)
		if _, err := adapter.BoardDetails(context.Background(), "-bad:fqbn:x"); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("invalid FQBN error = %v, want ErrValidation", err)
		}
		if len(fr.calls) != 0 {
			t.Fatalf("runner must not be called for invalid FQBN")
		}
	})

	t.Run("classifies missing core to ErrCoreNotInstalled", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{
				Stdout:   []byte(`{"error":"platform esp32:esp32 is not installed"}`),
				ExitCode: 1,
			}, nil
		})
		_, err := adapter.BoardDetails(context.Background(), "esp32:esp32:esp32")
		if !domain.IsCode(err, domain.ErrCoreNotInstalled) {
			t.Fatalf("missing core error = %v, want ErrCoreNotInstalled", err)
		}
	})

	t.Run("generic failure returns bounded details", func(t *testing.T) {
		huge := "HEAD:" + strings.Repeat("Z", 80*1024) + ":TAIL"
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{
				Stdout:   []byte(`{"error":"unknown board"}`),
				Stderr:   []byte(huge),
				ExitCode: 1,
			}, nil
		})
		_, err := adapter.BoardDetails(context.Background(), "arduino:avr:bogus")
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrInternal {
			t.Fatalf("generic error = %v, want ErrInternal", err)
		}
		stderr, _ := docErr.Details["stderr"].(string)
		if len(stderr) > 64*1024 || !strings.HasPrefix(stderr, "HEAD:") || !strings.HasSuffix(stderr, ":TAIL") {
			t.Fatalf("stderr not bounded head+tail: len=%d", len(stderr))
		}
	})

	t.Run("rejects truncated stdout", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{StdoutTruncated: true}, nil
		})
		if _, err := adapter.BoardDetails(context.Background(), "arduino:avr:nano"); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("truncated BoardDetails error = %v, want ErrOutputTruncated", err)
		}
	})
}

func TestCLIAdapter_CoreInstall(t *testing.T) {
	okFixture := readFixture(t, "core_install_ok.json")
	failFixture := readFixture(t, "core_install_fail.json")

	t.Run("update-index then install forces safe env and no unsafe flags", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: okFixture, ExitCode: 0, Duration: time.Second}, nil
		})
		res, err := adapter.CoreInstall(context.Background(), arduino.CoreInstallRequest{
			CoreSpec:    "esp32:esp32@3.1.1",
			UpdateIndex: true,
		})
		if err != nil {
			t.Fatalf("CoreInstall error = %v", err)
		}
		if !res.UpdatedIndex || res.CoreSpec != "esp32:esp32@3.1.1" {
			t.Fatalf("unexpected CoreInstallResult: %+v", res)
		}
		if len(fr.calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(fr.calls))
		}
		if !reflect.DeepEqual(fr.calls[0].Args, []string{"core", "update-index", "--json"}) {
			t.Fatalf("call[0].Args = %v", fr.calls[0].Args)
		}
		if !reflect.DeepEqual(fr.calls[1].Args, []string{"core", "install", "--json", "esp32:esp32@3.1.1"}) {
			t.Fatalf("call[1].Args = %v", fr.calls[1].Args)
		}
		for i, c := range fr.calls {
			assertNoUnsafeFlags(t, c.Args)
			if c.EnvOverrides["ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL"] != "false" {
				t.Fatalf("call[%d] missing forced ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL=false: %+v", i, c.EnvOverrides)
			}
			if c.Timeout != 300*time.Second {
				t.Fatalf("call[%d] timeout = %v, want 300s", i, c.Timeout)
			}
		}
	})

	t.Run("update-index failure fails fast without running install", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: []byte(`{"error":"network down"}`), ExitCode: 1}, nil
		})
		_, err := adapter.CoreInstall(context.Background(), arduino.CoreInstallRequest{
			CoreSpec:    "arduino:avr",
			UpdateIndex: true,
		})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrInstallFailed {
			t.Fatalf("err = %v, want ErrInstallFailed", err)
		}
		if docErr.Details["step"] != "update_index" {
			t.Fatalf("details[step] = %v, want update_index", docErr.Details["step"])
		}
		if len(fr.calls) != 1 {
			t.Fatalf("expected fail-fast with 1 call, got %d", len(fr.calls))
		}
	})

	t.Run("install failure returns ErrInstallFailed with bounded details", func(t *testing.T) {
		huge := "HEAD:" + strings.Repeat("X", 80*1024) + ":TAIL"
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: failFixture, Stderr: []byte(huge), ExitCode: 1}, nil
		})
		_, err := adapter.CoreInstall(context.Background(), arduino.CoreInstallRequest{CoreSpec: "esp32:esp99"})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrInstallFailed {
			t.Fatalf("err = %v, want ErrInstallFailed", err)
		}
		stderr, _ := docErr.Details["stderr"].(string)
		if len(stderr) > 64*1024 || !strings.HasPrefix(stderr, "HEAD:") || !strings.HasSuffix(stderr, ":TAIL") {
			t.Fatalf("stderr not bounded head+tail: len=%d", len(stderr))
		}
	})

	t.Run("rejects invalid CoreSpec before runner", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, nil)
		if _, err := adapter.CoreInstall(context.Background(), arduino.CoreInstallRequest{CoreSpec: "https://evil.example/pkg"}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("err = %v, want ErrValidation", err)
		}
		if len(fr.calls) != 0 {
			t.Fatalf("runner must not be called for invalid CoreSpec")
		}
	})

	t.Run("rejects truncated stdout", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{StdoutTruncated: true}, nil
		})
		if _, err := adapter.CoreInstall(context.Background(), arduino.CoreInstallRequest{CoreSpec: "arduino:avr"}); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("err = %v, want ErrOutputTruncated", err)
		}
	})
}

func TestCLIAdapter_LibList(t *testing.T) {
	fixture := readFixture(t, "lib_list.json")

	t.Run("parses sorted installed libraries with flags", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: fixture, ExitCode: 0}, nil
		})
		libs, err := adapter.LibList(context.Background(), arduino.LibListRequest{
			All:       true,
			Updatable: true,
			FQBN:      "esp32:esp32:esp32",
		})
		if err != nil {
			t.Fatalf("LibList error = %v", err)
		}
		wantArgs := []string{"lib", "list", "--json", "--all", "--updatable", "-b", "esp32:esp32:esp32"}
		if len(fr.calls) != 1 || !reflect.DeepEqual(fr.calls[0].Args, wantArgs) {
			t.Fatalf("calls = %+v, want args %v", fr.calls, wantArgs)
		}
		assertNoUnsafeFlags(t, fr.calls[0].Args)
		if len(libs) != 3 {
			t.Fatalf("len(libs) = %d, want 3", len(libs))
		}
		// Sorted by Name, then Version, then Location.
		if libs[0].Name != "ArduinoJson" || libs[1].Name != "PubSubClient" || libs[2].Name != "Wire" {
			t.Fatalf("unexpected sort order: %+v", libs)
		}
		if libs[2].ContainerPlatform != "esp32:esp32@3.1.1" {
			t.Errorf("libs[2].ContainerPlatform = %q", libs[2].ContainerPlatform)
		}
	})

	t.Run("rejects invalid FQBN, v0 array, and truncated stdout", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, nil)
		if _, err := adapter.LibList(context.Background(), arduino.LibListRequest{FQBN: "-bad:x:y"}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("err = %v, want ErrValidation", err)
		}
		if len(fr.calls) != 0 {
			t.Fatalf("runner must not be called for invalid FQBN")
		}
		v0Adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: []byte(`[]`)}, nil
		})
		if _, err := v0Adapter.LibList(context.Background(), arduino.LibListRequest{}); !domain.IsCode(err, domain.ErrParseJSON) {
			t.Fatalf("v0 LibList error = %v, want ErrParseJSON", err)
		}
		truncAdapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{StdoutTruncated: true}, nil
		})
		if _, err := truncAdapter.LibList(context.Background(), arduino.LibListRequest{}); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("truncated LibList error = %v, want ErrOutputTruncated", err)
		}
	})
}

func TestCLIAdapter_LibSearch(t *testing.T) {
	fixture := readFixture(t, "lib_search.json")

	t.Run("tokenizes query, enforces default limit, and parses hits", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: fixture, ExitCode: 0}, nil
		})
		res, err := adapter.LibSearch(context.Background(), arduino.LibSearchRequest{
			Query: "  Adafruit   GFX  ",
		})
		if err != nil {
			t.Fatalf("LibSearch error = %v", err)
		}
		wantArgs := []string{"lib", "search", "--json", "--omit-releases-details", "Adafruit", "GFX"}
		if len(fr.calls) != 1 || !reflect.DeepEqual(fr.calls[0].Args, wantArgs) {
			t.Fatalf("calls = %+v, want args %v", fr.calls, wantArgs)
		}
		if fr.calls[0].MaxStdoutBytes != 16*1024*1024 || fr.calls[0].Timeout != 30*time.Second {
			t.Fatalf("unexpected runner limits: cap=%d timeout=%v", fr.calls[0].MaxStdoutBytes, fr.calls[0].Timeout)
		}
		assertNoUnsafeFlags(t, fr.calls[0].Args)
		if res.TotalMatches != 3 || res.Returned != 3 || res.Truncated {
			t.Fatalf("unexpected counts: %+v", res)
		}
		if res.Libraries[1].Name != "Adafruit GFX Library" || res.Libraries[1].AvailableVersionsCount != 3 || res.Libraries[1].LatestVersion != "1.11.11" {
			t.Fatalf("unexpected hit[1]: %+v", res.Libraries[1])
		}
	})

	t.Run("applies limit and sets Truncated", func(t *testing.T) {
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: fixture, ExitCode: 0}, nil
		})
		res, err := adapter.LibSearch(context.Background(), arduino.LibSearchRequest{
			Query: "lib",
			Limit: 2,
		})
		if err != nil {
			t.Fatalf("LibSearch error = %v", err)
		}
		if res.TotalMatches != 3 || res.Returned != 2 || !res.Truncated || len(res.Libraries) != 2 {
			t.Fatalf("unexpected truncated result: %+v", res)
		}
	})

	t.Run("validates limit bounds, query, v0 array, and truncation", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, nil)
		for _, limit := range []int{-1, 101} {
			if _, err := adapter.LibSearch(context.Background(), arduino.LibSearchRequest{Query: "wifi", Limit: limit}); !domain.IsCode(err, domain.ErrValidation) {
				t.Errorf("limit=%d err=%v, want ErrValidation", limit, err)
			}
		}
		if _, err := adapter.LibSearch(context.Background(), arduino.LibSearchRequest{Query: "wifi --zip-path"}); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("flag injection query err=%v, want ErrValidation", err)
		}
		if len(fr.calls) != 0 {
			t.Fatalf("runner must not be called on invalid inputs")
		}
		v0Adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: []byte(`[]`)}, nil
		})
		if _, err := v0Adapter.LibSearch(context.Background(), arduino.LibSearchRequest{Query: "wifi"}); !domain.IsCode(err, domain.ErrParseJSON) {
			t.Fatalf("v0 LibSearch error = %v, want ErrParseJSON", err)
		}
		truncAdapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{StdoutTruncated: true}, nil
		})
		if _, err := truncAdapter.LibSearch(context.Background(), arduino.LibSearchRequest{Query: "wifi"}); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("truncated LibSearch error = %v, want ErrOutputTruncated", err)
		}
	})
}

func TestCLIAdapter_LibInstall(t *testing.T) {
	okFixture := readFixture(t, "lib_install_ok.json")
	failFixture := readFixture(t, "lib_install_fail.json")

	t.Run("update-index then install with --no-deps forces safe env", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: okFixture, ExitCode: 0, Duration: 2 * time.Second}, nil
		})
		res, err := adapter.LibInstall(context.Background(), arduino.LibInstallRequest{
			LibrarySpec: "Adafruit GFX Library@1.11.11",
			UpdateIndex: true,
			NoDeps:      true,
		})
		if err != nil {
			t.Fatalf("LibInstall error = %v", err)
		}
		if !res.UpdatedIndex || !res.NoDeps || res.LibrarySpec != "Adafruit GFX Library@1.11.11" {
			t.Fatalf("unexpected LibInstallResult: %+v", res)
		}
		if len(fr.calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(fr.calls))
		}
		if !reflect.DeepEqual(fr.calls[0].Args, []string{"lib", "update-index", "--json"}) {
			t.Fatalf("call[0].Args = %v", fr.calls[0].Args)
		}
		if !reflect.DeepEqual(fr.calls[1].Args, []string{"lib", "install", "--json", "--no-deps", "Adafruit GFX Library@1.11.11"}) {
			t.Fatalf("call[1].Args = %v", fr.calls[1].Args)
		}
		for i, c := range fr.calls {
			assertNoUnsafeFlags(t, c.Args)
			if c.EnvOverrides["ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL"] != "false" {
				t.Fatalf("call[%d] missing forced ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL=false", i)
			}
			if c.Timeout != 180*time.Second {
				t.Fatalf("call[%d] timeout = %v, want 180s", i, c.Timeout)
			}
		}
	})

	t.Run("update-index failure fails fast without running install", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: []byte(`{"error":"index unreachable"}`), ExitCode: 1}, nil
		})
		_, err := adapter.LibInstall(context.Background(), arduino.LibInstallRequest{
			LibrarySpec: "ArduinoJson",
			UpdateIndex: true,
		})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrInstallFailed || docErr.Details["step"] != "update_index" {
			t.Fatalf("err = %v, want ErrInstallFailed step=update_index", err)
		}
		if len(fr.calls) != 1 {
			t.Fatalf("expected fail-fast with 1 call, got %d", len(fr.calls))
		}
	})

	t.Run("install failure returns ErrInstallFailed with bounded details", func(t *testing.T) {
		huge := "HEAD:" + strings.Repeat("Q", 80*1024) + ":TAIL"
		adapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{Stdout: failFixture, Stderr: []byte(huge), ExitCode: 1}, nil
		})
		_, err := adapter.LibInstall(context.Background(), arduino.LibInstallRequest{LibrarySpec: "NoSuchLib@9.9.9"})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrInstallFailed {
			t.Fatalf("err = %v, want ErrInstallFailed", err)
		}
		stderr, _ := docErr.Details["stderr"].(string)
		if len(stderr) > 64*1024 || !strings.HasPrefix(stderr, "HEAD:") || !strings.HasSuffix(stderr, ":TAIL") {
			t.Fatalf("stderr not bounded head+tail: len=%d", len(stderr))
		}
	})

	t.Run("rejects unsafe LibrarySpec and truncated stdout", func(t *testing.T) {
		adapter, fr, _, _ := newTestAdapter(t, nil)
		for _, spec := range []string{"https://evil.com/x.zip", "MyLib.git", "--zip-path"} {
			if _, err := adapter.LibInstall(context.Background(), arduino.LibInstallRequest{LibrarySpec: spec}); !domain.IsCode(err, domain.ErrValidation) {
				t.Errorf("spec=%q err=%v, want ErrValidation", spec, err)
			}
		}
		if len(fr.calls) != 0 {
			t.Fatalf("runner must not be called for unsafe LibrarySpec")
		}
		truncAdapter, _, _, _ := newTestAdapter(t, func(_ context.Context, _ execx.CommandSpec) (execx.CommandResult, error) {
			return execx.CommandResult{StdoutTruncated: true}, nil
		})
		if _, err := truncAdapter.LibInstall(context.Background(), arduino.LibInstallRequest{LibrarySpec: "ArduinoJson"}); !domain.IsCode(err, domain.ErrOutputTruncated) {
			t.Fatalf("err = %v, want ErrOutputTruncated", err)
		}
	})
}
