package crash

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
)

type fakeArtifactResolver struct {
	called bool
	req    artifacts.ResolveELFRequest
	res    *artifacts.ELFResolution
	err    error
}

func (f *fakeArtifactResolver) RecordManifest(ctx context.Context, req artifacts.RecordManifestRequest) (*artifacts.BuildManifest, error) {
	return nil, domain.NewError(domain.ErrInternal, "unexpected RecordManifest call", "")
}

func (f *fakeArtifactResolver) Resolve(ctx context.Context, req artifacts.ResolveELFRequest) (*artifacts.ELFResolution, error) {
	f.called = true
	f.req = req
	return f.res, f.err
}

type fakeToolchainResolver struct {
	called bool
	req    ToolchainRequest
	res    *ToolchainResolution
	err    error
}

func (f *fakeToolchainResolver) Resolve(ctx context.Context, req ToolchainRequest) (*ToolchainResolution, error) {
	f.called = true
	f.req = req
	return f.res, f.err
}

type fakeRunner struct {
	called bool
	spec   execx.CommandSpec
	res    execx.CommandResult
	err    error
}

func (f *fakeRunner) Run(ctx context.Context, spec execx.CommandSpec) (execx.CommandResult, error) {
	f.called = true
	f.spec = spec
	return f.res, f.err
}

func TestAddr2LineDecoder_HappyPathAndOutputParsing(t *testing.T) {
	raw := loadCrashFixture(t, "esp32_xtensa_load_prohibited.txt")
	art := &fakeArtifactResolver{
		res: &artifacts.ELFResolution{
			ELFPath:      `C:\ws\build\sketch.ino.elf`,
			BuildPath:    `C:\ws\build`,
			ELFSHA256:    "deadbeef",
			ManifestFQBN: "esp32:esp32:esp32s3",
			CompilerPath: `C:\Arduino15\packages\esp32\tools\esp-x32\2411\bin`,
			Freshness:    artifacts.FreshnessFresh,
		},
	}
	tc := &fakeToolchainResolver{
		res: &ToolchainResolution{
			Addr2LinePath: `C:\Arduino15\packages\esp32\tools\esp-x32\2411\bin\xtensa-esp-elf-addr2line.exe`,
			Source:        "manifest_compiler_path",
			Version:       "2411",
		},
	}
	fakeOut := strings.Join([]string{
		`0x400d1234: crashFunc(int) at C:\Users\dev\sketch\sketch.ino:42 (discriminator 2)`,
		` (inlined by) loop at C:\Users\dev\sketch\sketch.ino:88`,
		`0x00000000400d155d: ?? ??:0`,
		`0x400d2a18: setup() at ??:?`,
		`0x40089abc: app_main at /home/dev/main.c:12 (discriminator 1)`,
	}, "\n") + "\n"
	runner := &fakeRunner{
		res: execx.CommandResult{Stdout: []byte(fakeOut)},
	}

	dec := NewAddr2LineDecoder(art, tc, runner)
	res, err := dec.Decode(context.Background(), DecodeRequest{
		CrashLog:  raw,
		SketchDir: "sketch",
		FQBN:      "esp32:esp32:esp32s3",
	})
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if !res.Symbolicated {
		t.Fatalf("Symbolicated = false, want true")
	}
	if res.ELFPath != art.res.ELFPath || res.ELFSHA256 != "deadbeef" {
		t.Fatalf("ELF metadata mismatch: %+v", res)
	}
	if res.ToolchainSource != "manifest_compiler_path" || res.ToolchainVersion != "2411" {
		t.Fatalf("Toolchain metadata mismatch: %+v", res)
	}

	wantArgs := []string{"-pfiaC", "-e", art.res.ELFPath, "0x400d1234", "0x400d155d", "0x400d2a18", "0x40089abc"}
	if !reflect.DeepEqual(runner.spec.Args, wantArgs) {
		t.Fatalf("addr2line args = %v, want %v", runner.spec.Args, wantArgs)
	}
	if runner.spec.Timeout != DefaultAddr2LineTimeout {
		t.Fatalf("Timeout = %v, want %v", runner.spec.Timeout, DefaultAddr2LineTimeout)
	}
	if runner.spec.MaxStdoutBytes != DefaultAddr2LineMaxStdoutBytes || runner.spec.MaxStderrBytes != DefaultAddr2LineMaxStderrBytes {
		t.Fatalf("caps mismatch: stdout=%d stderr=%d", runner.spec.MaxStdoutBytes, runner.spec.MaxStderrBytes)
	}

	wantFrames := []DecodedFrame{
		{
			Index:         0,
			Address:       "0x400d1234",
			Function:      "crashFunc(int)",
			File:          `C:\Users\dev\sketch\sketch.ino`,
			Line:          42,
			Discriminator: 2,
			Resolved:      true,
		},
		{
			Index:    1,
			Address:  "0x400d1234",
			Function: "loop",
			File:     `C:\Users\dev\sketch\sketch.ino`,
			Line:     88,
			Inlined:  true,
			Resolved: true,
		},
		{
			Index:    2,
			Address:  "0x400d155d",
			Function: "??",
			File:     "??",
			Line:     0,
			Resolved: false,
		},
		{
			Index:    3,
			Address:  "0x400d2a18",
			Function: "setup()",
			File:     "??",
			Line:     0,
			Resolved: true,
		},
		{
			Index:         4,
			Address:       "0x40089abc",
			Function:      "app_main",
			File:          "/home/dev/main.c",
			Line:          12,
			Discriminator: 1,
			Resolved:      true,
		},
	}
	if !reflect.DeepEqual(res.Frames, wantFrames) {
		t.Fatalf("Frames mismatch:\ngot:  %+v\nwant: %+v", res.Frames, wantFrames)
	}
}

func TestAddr2LineDecoder_ZeroAddressShortCircuit(t *testing.T) {
	raw := loadCrashFixture(t, "esp32_brownout.txt")
	art := &fakeArtifactResolver{}
	tc := &fakeToolchainResolver{}
	runner := &fakeRunner{}

	dec := NewAddr2LineDecoder(art, tc, runner)
	res, err := dec.Decode(context.Background(), DecodeRequest{
		CrashLog:  raw,
		SketchDir: "sketch",
	})
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if res.Symbolicated {
		t.Fatalf("Symbolicated = true, want false")
	}
	if res.Crash.Type != CrashTypeBrownout {
		t.Fatalf("Crash.Type = %q, want %q", res.Crash.Type, CrashTypeBrownout)
	}
	if art.called || tc.called || runner.called {
		t.Fatalf("short-circuit violated: art=%v tc=%v runner=%v", art.called, tc.called, runner.called)
	}
}

func TestAddr2LineDecoder_ParseOnlyWithoutSketchOrArtifactPaths(t *testing.T) {
	raw := loadCrashFixture(t, "esp32_xtensa_load_prohibited.txt")
	art := &fakeArtifactResolver{}
	tc := &fakeToolchainResolver{}
	runner := &fakeRunner{}

	dec := NewAddr2LineDecoder(art, tc, runner)
	res, err := dec.Decode(context.Background(), DecodeRequest{
		CrashLog: raw,
	})
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if res.Symbolicated {
		t.Fatalf("Symbolicated = true, want false")
	}
	if res.Hint == "" {
		t.Fatalf("expected non-empty Hint in parse-only mode")
	}
	if res.Crash.Type != CrashTypeGuruMeditation {
		t.Fatalf("Crash.Type = %q, want %q", res.Crash.Type, CrashTypeGuruMeditation)
	}
	if len(res.Crash.Registers) == 0 || len(res.Crash.Addresses) == 0 {
		t.Fatalf("expected parsed registers and addresses, got regs=%d addrs=%d", len(res.Crash.Registers), len(res.Crash.Addresses))
	}
	if art.called || tc.called || runner.called {
		t.Fatalf("parse-only short-circuit violated: art=%v tc=%v runner=%v", art.called, tc.called, runner.called)
	}
}

func TestAddr2LineDecoder_FreshnessGateAndWarnings(t *testing.T) {
	raw := loadCrashFixture(t, "esp32_xtensa_load_prohibited.txt")

	for _, status := range []artifacts.FreshnessStatus{
		artifacts.FreshnessStaleSourcesModified,
		artifacts.FreshnessStaleELFMismatch,
		artifacts.FreshnessStaleFQBNMismatch,
	} {
		t.Run("blocks_"+string(status), func(t *testing.T) {
			art := &fakeArtifactResolver{
				res: &artifacts.ELFResolution{
					ELFPath:       "/ws/build/a.elf",
					BuildPath:     "/ws/build",
					ManifestFQBN:  "esp32:esp32:esp32",
					Freshness:     status,
					ModifiedFiles: []string{"main.ino"},
					AddedFiles:    []string{"new.h"},
					DeletedFiles:  []string{"old.h"},
				},
			}
			tc := &fakeToolchainResolver{}
			runner := &fakeRunner{}
			dec := NewAddr2LineDecoder(art, tc, runner)
			_, err := dec.Decode(context.Background(), DecodeRequest{
				CrashLog:  raw,
				SketchDir: "sketch",
				FQBN:      "esp32:esp32:esp32s3",
			})
			docErr, ok := domain.AsDoctorError(err)
			if !ok || docErr.Code != domain.ErrStaleELF {
				t.Fatalf("err = %v, want ErrStaleELF", err)
			}
			for _, key := range []string{"freshness", "elf_path", "build_path", "manifest_fqbn", "requested_fqbn", "modified_files", "added_files", "deleted_files"} {
				if _, exists := docErr.Details[key]; !exists {
					t.Errorf("missing detail key %q in %v", key, docErr.Details)
				}
			}
			if tc.called || runner.called {
				t.Fatalf("must not invoke toolchain or runner on stale ELF")
			}
		})
	}

	t.Run("allow_stale_elf overrides and warns", func(t *testing.T) {
		art := &fakeArtifactResolver{
			res: &artifacts.ELFResolution{
				ELFPath:       "/ws/build/a.elf",
				BuildPath:     "/ws/build",
				Freshness:     artifacts.FreshnessStaleSourcesModified,
				ModifiedFiles: []string{"sketch.ino"},
			},
		}
		tc := &fakeToolchainResolver{res: &ToolchainResolution{Addr2LinePath: "/bin/addr2line", Source: "esp32_core3_x32"}}
		runner := &fakeRunner{res: execx.CommandResult{Stdout: []byte("0x400d1234: fn at sketch.ino:1\n")}}

		dec := NewAddr2LineDecoder(art, tc, runner)
		res, err := dec.Decode(context.Background(), DecodeRequest{
			CrashLog:      raw,
			SketchDir:     "sketch",
			AllowStaleELF: true,
		})
		if err != nil {
			t.Fatalf("Decode() error = %v", err)
		}
		if !res.StaleELFAllowed || !res.Symbolicated {
			t.Fatalf("expected StaleELFAllowed=true and Symbolicated=true, got %+v", res)
		}
		joined := strings.Join(res.Warnings, " | ")
		if !strings.Contains(joined, "stale_sources_modified") || !strings.Contains(joined, "sketch.ino") {
			t.Fatalf("expected stale warning with file list, got %q", joined)
		}
	})

	t.Run("unverified_mtime_only warning propagated", func(t *testing.T) {
		art := &fakeArtifactResolver{
			res: &artifacts.ELFResolution{
				ELFPath:   "/ws/build/a.elf",
				Freshness: artifacts.FreshnessUnverifiedMtimeOnly,
				Warning:   "checked using mtime only",
			},
		}
		tc := &fakeToolchainResolver{res: &ToolchainResolution{Addr2LinePath: "/bin/addr2line"}}
		runner := &fakeRunner{res: execx.CommandResult{Stdout: []byte("0x400d1234: fn at sketch.ino:1\n")}}

		dec := NewAddr2LineDecoder(art, tc, runner)
		res, err := dec.Decode(context.Background(), DecodeRequest{
			CrashLog:  raw,
			SketchDir: "sketch",
		})
		if err != nil {
			t.Fatalf("Decode() error = %v", err)
		}
		if !strings.Contains(strings.Join(res.Warnings, " | "), "checked using mtime only") {
			t.Fatalf("warning not propagated: %v", res.Warnings)
		}
	})
}

func TestAddr2LineDecoder_ErrorsAndValidation(t *testing.T) {
	raw := loadCrashFixture(t, "esp32_xtensa_load_prohibited.txt")
	freshArt := &fakeArtifactResolver{
		res: &artifacts.ELFResolution{ELFPath: "/ws/a.elf", Freshness: artifacts.FreshnessFresh},
	}
	okTC := &fakeToolchainResolver{res: &ToolchainResolution{Addr2LinePath: "/bin/addr2line"}}

	// Nil deps -> ErrInternal.
	if _, err := NewAddr2LineDecoder(nil, okTC, &fakeRunner{}).Decode(context.Background(), DecodeRequest{CrashLog: raw}); !domain.IsCode(err, domain.ErrInternal) {
		t.Fatalf("nil artifactResolver err = %v, want ErrInternal", err)
	}
	// Empty crash log -> ErrValidation.
	if _, err := NewAddr2LineDecoder(freshArt, okTC, &fakeRunner{}).Decode(context.Background(), DecodeRequest{CrashLog: "  "}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("empty log err = %v, want ErrValidation", err)
	}
	// Invalid FQBN -> ErrValidation.
	if _, err := NewAddr2LineDecoder(freshArt, okTC, &fakeRunner{}).Decode(context.Background(), DecodeRequest{CrashLog: raw, FQBN: "--bad"}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("invalid fqbn err = %v, want ErrValidation", err)
	}

	// ErrCLINotFound -> ErrToolchainNotFound.
	runnerMissing := &fakeRunner{err: domain.NewError(domain.ErrCLINotFound, "not found", "")}
	if _, err := NewAddr2LineDecoder(freshArt, okTC, runnerMissing).Decode(context.Background(), DecodeRequest{CrashLog: raw, SketchDir: "sketch"}); !domain.IsCode(err, domain.ErrToolchainNotFound) {
		t.Fatalf("cli not found err = %v, want ErrToolchainNotFound", err)
	}

	// StdoutTruncated -> ErrOutputTruncated.
	runnerTrunc := &fakeRunner{res: execx.CommandResult{StdoutTruncated: true}}
	if _, err := NewAddr2LineDecoder(freshArt, okTC, runnerTrunc).Decode(context.Background(), DecodeRequest{CrashLog: raw, SketchDir: "sketch"}); !domain.IsCode(err, domain.ErrOutputTruncated) {
		t.Fatalf("truncated err = %v, want ErrOutputTruncated", err)
	}

	// Non-zero exit -> ErrInternal with details.
	runnerFail := &fakeRunner{res: execx.CommandResult{ExitCode: 2, Stderr: []byte("bad elf")}}
	_, err := NewAddr2LineDecoder(freshArt, okTC, runnerFail).Decode(context.Background(), DecodeRequest{CrashLog: raw, SketchDir: "sketch", Timeout: 5 * time.Second})
	docErr, ok := domain.AsDoctorError(err)
	if !ok || docErr.Code != domain.ErrInternal {
		t.Fatalf("nonzero exit err = %v, want ErrInternal", err)
	}
	if docErr.Details["exit_code"] != 2 || docErr.Details["stderr"] != "bad elf" || docErr.Details["addr2line_path"] != "/bin/addr2line" || docErr.Details["elf_path"] != "/ws/a.elf" {
		t.Fatalf("nonzero exit details = %v", docErr.Details)
	}

	// Timeout propagated as-is.
	runnerTimeout := &fakeRunner{err: domain.NewError(domain.ErrTimeout, "timed out", "")}
	if _, err := NewAddr2LineDecoder(freshArt, okTC, runnerTimeout).Decode(context.Background(), DecodeRequest{CrashLog: raw, SketchDir: "sketch"}); !domain.IsCode(err, domain.ErrTimeout) {
		t.Fatalf("timeout err = %v, want ErrTimeout", err)
	}
}

func TestAddr2LineDecoder_RefinesArchFromManifestFQBN(t *testing.T) {
	// abort() alone leaves Arch unknown and ChipHint empty so ManifestFQBN refines both.
	raw := "abort() was called at PC 0x42001234 on core 0\n"
	art := &fakeArtifactResolver{
		res: &artifacts.ELFResolution{
			ELFPath:      "/ws/build/c3.elf",
			ManifestFQBN: "esp32:esp32:esp32c3",
			Freshness:    artifacts.FreshnessFresh,
		},
	}
	tc := &fakeToolchainResolver{
		res: &ToolchainResolution{Addr2LinePath: "/bin/addr2line", Source: "esp32_core3_rv32"},
	}
	runner := &fakeRunner{
		res: execx.CommandResult{Stdout: []byte("0x42001234: loop() at C:\\sketch\\main.ino:10\n")},
	}
	res, err := NewAddr2LineDecoder(art, tc, runner).Decode(context.Background(), DecodeRequest{
		CrashLog:  raw,
		SketchDir: "sketch",
	})
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if tc.req.Arch != domain.ArchESP32RISCV || tc.req.ChipHint != "esp32c3" {
		t.Fatalf("tc.req = (%q, %q), want (esp32_riscv, esp32c3)", tc.req.Arch, tc.req.ChipHint)
	}
	if res.Crash.Arch != domain.ArchESP32RISCV || res.Crash.ChipHint != "esp32c3" {
		t.Fatalf("res.Crash = (%q, %q), want (esp32_riscv, esp32c3)", res.Crash.Arch, res.Crash.ChipHint)
	}
}

func TestParseAddr2LineOutput_MaxDecodedFramesCap(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < MaxDecodedFrames+50; i++ {
		sb.WriteString("0x42001234: fn() at sketch.ino:10\n")
	}
	frames, truncated := parseAddr2LineOutput(sb.String())
	if !truncated {
		t.Fatalf("expected truncated=true for > %d frames", MaxDecodedFrames)
	}
	if len(frames) != MaxDecodedFrames {
		t.Fatalf("len(frames) = %d, want %d", len(frames), MaxDecodedFrames)
	}
}
