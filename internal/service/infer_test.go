package service

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/crash"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/serialmon"
)

func validPortPair() (string, string) {
	return validPort(), altPort()
}

func writeFakeELF(t *testing.T, elfPath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(elfPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(elfPath, append([]byte{0x7f, 'E', 'L', 'F'}, make([]byte, 32)...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeManifestFile(t *testing.T, buildDir, fqbn string) {
	t.Helper()
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := `{
  "schema_version": 1,
  "sketch_rel_path": "blink",
  "fqbn": "` + fqbn + `",
  "elf_rel_path": "blink.ino.elf",
  "elf_sha256": "deadbeef",
  "elf_size_bytes": 1234,
  "built_at_utc": "2026-12-27T00:00:00Z",
  "sources": []
}
`
	if err := os.WriteFile(filepath.Join(buildDir, artifacts.ManifestFilename), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInferFQBN_SketchYAMLParser(t *testing.T) {
	t.Run("default_fqbn with BOM CRLF quotes and comment", func(t *testing.T) {
		yamlText := "\xef\xbb\xbf# top comment\r\ndefault_fqbn: \"esp32:esp32:esp32s3\" # inline comment\r\n"
		got, err := parseSketchYAML([]byte(yamlText))
		if err != nil {
			t.Fatalf("parseSketchYAML error = %v", err)
		}
		if got != "esp32:esp32:esp32s3" {
			t.Fatalf("got %q, want esp32:esp32:esp32s3", got)
		}
	})

	t.Run("default_profile resolves profile fqbn and ignores nested platforms keys", func(t *testing.T) {
		yamlText := strings.Join([]string{
			"default_profile: 'prod' # use production profile",
			"profiles:",
			"  dev:",
			"    fqbn: esp32:esp32:esp32",
			"  prod:",
			"    platforms:",
			"      - platform: esp32:esp32 (3.0.0)",
			"        fqbn: bad:nested:should_ignore",
			"      fqbn: bad:nested:same_indent_ignore",
			"    fqbn: 'esp32:esp32:esp32c3' # real fqbn",
		}, "\r\n")
		got, err := parseSketchYAML([]byte(yamlText))
		if err != nil {
			t.Fatalf("parseSketchYAML error = %v", err)
		}
		if got != "esp32:esp32:esp32c3" {
			t.Fatalf("got %q, want esp32:esp32:esp32c3", got)
		}
	})

	t.Run("default_fqbn takes precedence over default_profile", func(t *testing.T) {
		yamlText := strings.Join([]string{
			"default_profile: prod",
			"default_fqbn: arduino:avr:uno",
			"profiles:",
			"  prod:",
			"    fqbn: esp32:esp32:esp32",
		}, "\n")
		got, err := parseSketchYAML([]byte(yamlText))
		if err != nil {
			t.Fatalf("parseSketchYAML error = %v", err)
		}
		if got != "arduino:avr:uno" {
			t.Fatalf("got %q, want arduino:avr:uno", got)
		}
	})

	t.Run("nested platforms before fqbn still resolves profile fqbn", func(t *testing.T) {
		yamlText := strings.Join([]string{
			"default_profile: main",
			"profiles:",
			"  main:",
			"    platforms:",
			"      - platform: arduino:avr",
			"        platform_index_url: https://example.com/idx.json",
			"    fqbn: arduino:avr:nano",
		}, "\n")
		got, err := parseSketchYAML([]byte(yamlText))
		if err != nil {
			t.Fatalf("parseSketchYAML error = %v", err)
		}
		if got != "arduino:avr:nano" {
			t.Fatalf("got %q, want arduino:avr:nano", got)
		}
	})
}

func TestResolveFQBN_PrecedenceAndValidation(t *testing.T) {
	t.Run("explicit beats sketch.yaml manifest and board_list", func(t *testing.T) {
		h := newTestHarness(t)
		buildDir := filepath.Join(h.ws, "build-exp")
		writeManifestFile(t, buildDir, "esp8266:esp8266:nodemcuv2")
		if err := os.WriteFile(filepath.Join(h.sketchDir, "sketch.yaml"), []byte("default_fqbn: arduino:avr:uno\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			t.Fatal("BoardList must not be called when explicit FQBN is provided")
			return nil, nil
		}

		got, err := h.svc.resolveFQBN(context.Background(), "esp32:esp32:esp32s3", h.sketchDir, buildDir, "")
		if err != nil {
			t.Fatalf("resolveFQBN error = %v", err)
		}
		if got != "esp32:esp32:esp32s3" {
			t.Fatalf("got %q, want esp32:esp32:esp32s3", got)
		}
	})

	t.Run("sketch.yaml beats manifest and board_list", func(t *testing.T) {
		h := newTestHarness(t)
		buildDir := filepath.Join(h.ws, "build-yaml")
		writeManifestFile(t, buildDir, "esp8266:esp8266:nodemcuv2")
		if err := os.WriteFile(filepath.Join(h.sketchDir, "sketch.yaml"), []byte("default_fqbn: arduino:avr:uno\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			t.Fatal("BoardList must not be called when sketch.yaml provides FQBN")
			return nil, nil
		}

		got, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, buildDir, "")
		if err != nil {
			t.Fatalf("resolveFQBN error = %v", err)
		}
		if got != "arduino:avr:uno" {
			t.Fatalf("got %q, want arduino:avr:uno", got)
		}
	})

	t.Run("invalid FQBN in sketch.yaml fails with validation error mentioning sketch.yaml", func(t *testing.T) {
		h := newTestHarness(t)
		if err := os.WriteFile(filepath.Join(h.sketchDir, "sketch.yaml"), []byte("default_fqbn: --bad-fqbn\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, "", "")
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrValidation {
			t.Fatalf("err = %v, want VALIDATION_ERROR", err)
		}
		if !strings.Contains(docErr.Message, "sketch.yaml") {
			t.Fatalf("expected error message to mention sketch.yaml, got %q", docErr.Message)
		}
	})

	t.Run("oversized sketch.yaml (>256 KiB) rejected with VALIDATION_ERROR", func(t *testing.T) {
		h := newTestHarness(t)
		big := make([]byte, maxSketchYAMLBytes+1)
		for i := range big {
			big[i] = '#'
		}
		if err := os.WriteFile(filepath.Join(h.sketchDir, "sketch.yaml"), big, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, "", "")
		if !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("err = %v, want VALIDATION_ERROR", err)
		}
	})

	t.Run("symlink sketch.yaml rejected with WORKSPACE_ESCAPE", func(t *testing.T) {
		h := newTestHarness(t)
		outside := filepath.Join(t.TempDir(), "sketch.yaml")
		if err := os.WriteFile(outside, []byte("default_fqbn: arduino:avr:uno\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(h.sketchDir, "sketch.yaml")
		if err := os.Symlink(outside, linkPath); err != nil {
			t.Skipf("symlink creation not permitted in this environment: %v", err)
		}
		_, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, "", "")
		if !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			t.Fatalf("err = %v, want WORKSPACE_ESCAPE", err)
		}
	})

	t.Run("manifest beats board_list", func(t *testing.T) {
		h := newTestHarness(t)
		buildDir := filepath.Join(h.ws, "build-man")
		writeManifestFile(t, buildDir, "esp8266:esp8266:nodemcuv2")
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			t.Fatal("BoardList must not be called when manifest provides FQBN")
			return nil, nil
		}

		got, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, buildDir, "")
		if err != nil {
			t.Fatalf("resolveFQBN error = %v", err)
		}
		if got != "esp8266:esp8266:nodemcuv2" {
			t.Fatalf("got %q, want esp8266:esp8266:nodemcuv2", got)
		}
	})

	t.Run("corrupt manifest logs warning and falls through to unique board_list", func(t *testing.T) {
		h := newTestHarness(t)
		buildDir := filepath.Join(h.ws, "build-corrupt")
		if err := os.MkdirAll(buildDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(buildDir, artifacts.ManifestFilename), []byte("{corrupt"), 0o644); err != nil {
			t.Fatal(err)
		}
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return []arduino.DetectedPort{
				{
					Address: validPort(),
					MatchingBoards: []arduino.MatchingBoard{
						{Name: "ESP32 Dev", FQBN: "esp32:esp32:esp32"},
					},
				},
			}, nil
		}

		got, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, buildDir, "")
		if err != nil {
			t.Fatalf("resolveFQBN error = %v", err)
		}
		if got != "esp32:esp32:esp32" {
			t.Fatalf("got %q, want esp32:esp32:esp32", got)
		}
	})

	t.Run("board_list preferred port trims surrounding whitespace", func(t *testing.T) {
		h := newTestHarness(t)
		p1, p2 := validPortPair()
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return []arduino.DetectedPort{
				{Address: p1, MatchingBoards: []arduino.MatchingBoard{{FQBN: "esp32:esp32:esp32"}}},
				{Address: p2, MatchingBoards: []arduino.MatchingBoard{{FQBN: "arduino:avr:uno"}}},
			}, nil
		}

		got, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, "", "  "+p2+"  ")
		if err != nil {
			t.Fatalf("resolveFQBN error = %v", err)
		}
		if got != "arduino:avr:uno" {
			t.Fatalf("got %q, want arduino:avr:uno", got)
		}
	})

	t.Run("SketchUpload reuses BoardList snapshot between resolvePort and resolveFQBN", func(t *testing.T) {
		h := newTestHarness(t)
		p := validPort()
		var calls atomic.Int32
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			calls.Add(1)
			return []arduino.DetectedPort{
				{Address: p, MatchingBoards: []arduino.MatchingBoard{{FQBN: "esp32:esp32:esp32s3"}}},
			}, nil
		}
		h.cli.uploadFn = func(_ context.Context, req arduino.UploadRequest) (*arduino.UploadResult, error) {
			return &arduino.UploadResult{Success: true, Port: req.Port, FQBN: req.FQBN}, nil
		}

		out, err := h.svc.SketchUpload(context.Background(), UploadInput{
			SketchPath: h.sketchDir,
		})
		if err != nil {
			t.Fatalf("SketchUpload error = %v", err)
		}
		if !strings.EqualFold(out.Port, p) || out.FQBN != "esp32:esp32:esp32s3" {
			t.Fatalf("unexpected upload output: %+v", out)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("BoardList called %d times during SketchUpload, want 1", got)
		}
	})

	t.Run("board_list preferred port narrows candidates", func(t *testing.T) {
		h := newTestHarness(t)
		p1, p2 := validPortPair()
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return []arduino.DetectedPort{
				{Address: p1, MatchingBoards: []arduino.MatchingBoard{{FQBN: "esp32:esp32:esp32"}}},
				{Address: p2, MatchingBoards: []arduino.MatchingBoard{{FQBN: "arduino:avr:uno"}}},
			}, nil
		}

		got, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, "", p2)
		if err != nil {
			t.Fatalf("resolveFQBN error = %v", err)
		}
		if got != "arduino:avr:uno" {
			t.Fatalf("got %q, want arduino:avr:uno", got)
		}
	})

	t.Run("board_list preferred port with empty matching boards never borrows another port FQBN", func(t *testing.T) {
		h := newTestHarness(t)
		p1, p2 := validPortPair()
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return []arduino.DetectedPort{
				{Address: p1, MatchingBoards: nil},
				{Address: p2, MatchingBoards: []arduino.MatchingBoard{{FQBN: "arduino:avr:uno"}}},
			}, nil
		}

		_, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, "", p1)
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrValidation {
			t.Fatalf("resolveFQBN err = %v, want VALIDATION_ERROR", err)
		}
		if docErr.Details["port"] != p1 {
			t.Fatalf("details.port = %v, want %q", docErr.Details["port"], p1)
		}
		if cands, ok := docErr.Details["candidates"].([]string); !ok || len(cands) != 0 {
			t.Fatalf("candidates = %#v, want empty []string", docErr.Details["candidates"])
		}

		// Also verify end-to-end via SketchUpload with explicit port p1 and omitted FQBN.
		_, upErr := h.svc.SketchUpload(context.Background(), UploadInput{
			SketchPath: h.sketchDir,
			Port:       p1,
		})
		if !domain.IsCode(upErr, domain.ErrValidation) {
			t.Fatalf("SketchUpload err = %v, want VALIDATION_ERROR", upErr)
		}
	})

	t.Run("board_list preferred port absent never borrows another port FQBN", func(t *testing.T) {
		h := newTestHarness(t)
		p1, p2 := validPortPair()
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return []arduino.DetectedPort{
				{Address: p2, MatchingBoards: []arduino.MatchingBoard{{FQBN: "arduino:avr:uno"}}},
			}, nil
		}

		_, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, "", p1)
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrValidation {
			t.Fatalf("resolveFQBN err = %v, want VALIDATION_ERROR", err)
		}
		if docErr.Details["port"] != p1 {
			t.Fatalf("details.port = %v, want %q", docErr.Details["port"], p1)
		}
		if cands, ok := docErr.Details["candidates"].([]string); !ok || len(cands) != 0 {
			t.Fatalf("candidates = %#v, want empty []string", docErr.Details["candidates"])
		}
	})

	t.Run("board_list zero candidates returns ErrValidation with empty candidates", func(t *testing.T) {
		h := newTestHarness(t)
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return []arduino.DetectedPort{}, nil
		}
		_, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, "", "")
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrValidation {
			t.Fatalf("err = %v, want VALIDATION_ERROR", err)
		}
		cands, ok := docErr.Details["candidates"].([]string)
		if !ok || len(cands) != 0 {
			t.Fatalf("candidates = %#v, want empty []string", docErr.Details["candidates"])
		}
	})

	t.Run("board_list ambiguous candidates returns ErrValidation with sorted candidates", func(t *testing.T) {
		h := newTestHarness(t)
		p1, p2 := validPortPair()
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return []arduino.DetectedPort{
				{Address: p1, MatchingBoards: []arduino.MatchingBoard{{FQBN: "esp32:esp32:esp32s3"}, {FQBN: "esp32:esp32:esp32s3"}}},
				{Address: p2, MatchingBoards: []arduino.MatchingBoard{{FQBN: "arduino:avr:uno"}}},
			}, nil
		}
		_, err := h.svc.resolveFQBN(context.Background(), "", h.sketchDir, "", "")
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrValidation {
			t.Fatalf("err = %v, want VALIDATION_ERROR", err)
		}
		want := []string{"arduino:avr:uno", "esp32:esp32:esp32s3"}
		if got, _ := docErr.Details["candidates"].([]string); !reflect.DeepEqual(got, want) {
			t.Fatalf("candidates = %#v, want %#v", got, want)
		}
	})

	t.Run("memory_report compile=true infers FQBN when omitted", func(t *testing.T) {
		h := newTestHarness(t)
		if err := os.WriteFile(filepath.Join(h.sketchDir, "sketch.yaml"), []byte("default_fqbn: esp32:esp32:esp32\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var gotFQBN string
		h.cli.compileFn = func(_ context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
			gotFQBN = req.FQBN
			writeFakeELF(t, filepath.Join(req.BuildPath, "blink.ino.elf"))
			return &arduino.CompileResult{
				Success:   true,
				FQBN:      req.FQBN,
				SketchDir: req.SketchDir,
				BuildPath: req.BuildPath,
				Sections: []arduino.SectionSize{
					{Name: "text", Size: 1000, MaxSize: 100000},
				},
			}, nil
		}

		out, err := h.svc.MemoryReport(context.Background(), MemoryReportInput{
			SketchPath: h.sketchDir,
			Compile:    true,
		})
		if err != nil {
			t.Fatalf("MemoryReport error = %v", err)
		}
		if !out.Compiled || gotFQBN != "esp32:esp32:esp32" {
			t.Fatalf("compiled=%v fqbn=%q, want true / esp32:esp32:esp32", out.Compiled, gotFQBN)
		}
	})
}

func TestResolvePort_AcrossAllPortTools(t *testing.T) {
	t.Run("unique active session wins over board_list across monitor and diagnose tools", func(t *testing.T) {
		h := newTestHarness(t)
		p := validPort()
		pipe := newPipeSerialPort("booting\nREADY\n")
		h.opener.ports[strings.ToUpper(p)] = pipe
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			t.Fatal("BoardList must not be called when exactly one active session exists")
			return nil, nil
		}

		if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p}); err != nil {
			t.Fatalf("SerialMonitorStart error = %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if h.svc.serial.Status(p).Buffer.TotalEntries >= 2 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		// Read with omitted port.
		rOut, err := h.svc.SerialMonitorRead(context.Background(), SerialReadInput{})
		if err != nil || !strings.EqualFold(rOut.Port, p) {
			t.Fatalf("SerialMonitorRead port=%q err=%v, want %q", rOut.Port, err, p)
		}

		// Write with omitted port.
		wOut, err := h.svc.SerialMonitorWrite(context.Background(), SerialWriteInput{Data: "PING"})
		if err != nil || !strings.EqualFold(wOut.Port, p) {
			t.Fatalf("SerialMonitorWrite port=%q err=%v, want %q", wOut.Port, err, p)
		}

		// Reset with omitted port.
		rstOut, err := h.svc.SerialMonitorReset(context.Background(), SerialResetInput{PulseMS: 10})
		if err != nil || !strings.EqualFold(rstOut.Port, p) {
			t.Fatalf("SerialMonitorReset port=%q err=%v, want %q", rstOut.Port, err, p)
		}

		// Diagnose with omitted port.
		diagOut, err := h.svc.SerialDiagnose(context.Background(), SerialDiagnoseInput{})
		if err != nil || !strings.EqualFold(diagOut.Port, p) {
			t.Fatalf("SerialDiagnose port=%q err=%v, want %q", diagOut.Port, err, p)
		}

		// Stop with omitted port.
		stopOut, err := h.svc.SerialMonitorStop(context.Background(), SerialStopInput{})
		if err != nil || !strings.EqualFold(stopOut.Port, p) || stopOut.State != domain.PortStateClosed {
			t.Fatalf("SerialMonitorStop out=%+v err=%v, want port %q closed", stopOut, err, p)
		}
	})

	t.Run("multiple active sessions returns ambiguous validation error", func(t *testing.T) {
		h := newTestHarness(t)
		p1, p2 := validPortPair()
		h.opener.ports[strings.ToUpper(p1)] = newPipeSerialPort()
		h.opener.ports[strings.ToUpper(p2)] = newPipeSerialPort()
		if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p1}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p2}); err != nil {
			t.Fatal(err)
		}
		_, err := h.svc.SerialMonitorRead(context.Background(), SerialReadInput{})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrValidation {
			t.Fatalf("err = %v, want VALIDATION_ERROR", err)
		}
		if docErr.Details["source"] != "active_sessions" {
			t.Fatalf("source = %v, want active_sessions", docErr.Details["source"])
		}
		cands, _ := docErr.Details["candidates"].([]string)
		if len(cands) != 2 {
			t.Fatalf("candidates = %#v, want 2 ports", cands)
		}
	})

	t.Run("falls back to unique board_list port for start and upload", func(t *testing.T) {
		h := newTestHarness(t)
		p := validPort()
		h.opener.ports[strings.ToUpper(p)] = newPipeSerialPort()
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return []arduino.DetectedPort{
				{Address: "bad;port"},
				{Address: p, MatchingBoards: []arduino.MatchingBoard{{FQBN: "esp32:esp32:esp32"}}},
			}, nil
		}

		st, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{})
		if err != nil || !strings.EqualFold(st.Port, p) {
			t.Fatalf("SerialMonitorStart out=%+v err=%v, want %q", st, err, p)
		}
		if _, err := h.svc.SerialMonitorStop(context.Background(), SerialStopInput{Port: p}); err != nil {
			t.Fatal(err)
		}

		var gotPort, gotFQBN string
		h.cli.uploadFn = func(_ context.Context, req arduino.UploadRequest) (*arduino.UploadResult, error) {
			gotPort = req.Port
			gotFQBN = req.FQBN
			return &arduino.UploadResult{Success: true, Port: req.Port, FQBN: req.FQBN}, nil
		}
		up, err := h.svc.SketchUpload(context.Background(), UploadInput{SketchPath: h.sketchDir})
		if err != nil || !strings.EqualFold(up.Port, p) || up.FQBN != "esp32:esp32:esp32" {
			t.Fatalf("SketchUpload out=%+v err=%v, want port=%q fqbn=esp32:esp32:esp32", up, err, p)
		}
		if !strings.EqualFold(gotPort, p) || gotFQBN != "esp32:esp32:esp32" {
			t.Fatalf("upload req got port=%q fqbn=%q", gotPort, gotFQBN)
		}
	})

	t.Run("board_list zero and ambiguous ports return ErrValidation with candidates", func(t *testing.T) {
		h := newTestHarness(t)
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return nil, nil
		}
		_, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{})
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrValidation {
			t.Fatalf("zero port err = %v, want VALIDATION_ERROR", err)
		}
		if cands, ok := docErr.Details["candidates"].([]string); !ok || len(cands) != 0 {
			t.Fatalf("zero port candidates = %#v, want empty []string", docErr.Details["candidates"])
		}

		p1, p2 := validPortPair()
		h.cli.boardListFn = func(context.Context) ([]arduino.DetectedPort, error) {
			return []arduino.DetectedPort{{Address: p1}, {Address: p2}}, nil
		}
		_, err = h.svc.SerialDiagnose(context.Background(), SerialDiagnoseInput{})
		docErr, ok = domain.AsDoctorError(err)
		if !ok || docErr.Code != domain.ErrValidation {
			t.Fatalf("ambiguous port err = %v, want VALIDATION_ERROR", err)
		}
		if docErr.Details["source"] != "board_list" {
			t.Fatalf("source = %v, want board_list", docErr.Details["source"])
		}
		if cands, _ := docErr.Details["candidates"].([]string); len(cands) != 2 {
			t.Fatalf("ambiguous candidates = %#v, want 2", cands)
		}
	})
}

func TestSketchUpload_OneShotCompileFirstAndBootLogs(t *testing.T) {
	t.Run("compile_first without sketch_path rejected", func(t *testing.T) {
		h := newTestHarness(t)
		_, err := h.svc.SketchUpload(context.Background(), UploadInput{
			Port:         validPort(),
			FQBN:         "esp32:esp32:esp32",
			CompileFirst: true,
		})
		if !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("err = %v, want VALIDATION_ERROR", err)
		}
	})

	t.Run("wait_boot_ms bounds validated", func(t *testing.T) {
		h := newTestHarness(t)
		for _, bad := range []int{-1, serialmon.MaxWaitMS + 1} {
			_, err := h.svc.SketchUpload(context.Background(), UploadInput{
				SketchPath: h.sketchDir,
				Port:       validPort(),
				FQBN:       "esp32:esp32:esp32",
				WaitBootMS: bad,
			})
			if !domain.IsCode(err, domain.ErrValidation) {
				t.Fatalf("wait_boot_ms=%d err = %v, want VALIDATION_ERROR", bad, err)
			}
		}
	})

	t.Run("compile_first compiles before releasing active monitor and accepts non-existent input_dir", func(t *testing.T) {
		h := newTestHarness(t)
		p := validPort()
		// Use a real-clock coordinator so WaitMS actually waits for resumed reader lines.
		realSerial := serialmon.NewPortCoordinator(
			h.opener,
			serialmon.WithReleaseGrace(0),
			serialmon.WithPostResetSettle(0),
			serialmon.WithResumeBackoff([]time.Duration{0}),
		)
		t.Cleanup(func() { _ = realSerial.CloseAll(context.Background()) })
		h.svc.serial = realSerial

		h.opener.ports[strings.ToUpper(p)] = newPipeSerialPort("old-line-1\nold-line-2\n")
		if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if h.svc.serial.Status(p).Buffer.TotalEntries >= 2 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		newBuildDir := filepath.Join(h.ws, "fresh-oneshot-build")
		var compileState domain.PortState
		var uploadInputDir string
		h.cli.compileFn = func(_ context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
			// During compile, monitor MUST still be active (compile runs BEFORE WithUploadLock).
			compileState = h.svc.serial.Status(p).State
			if err := os.MkdirAll(req.BuildPath, 0o755); err != nil {
				return nil, err
			}
			writeFakeELF(t, filepath.Join(req.BuildPath, "blink.ino.elf"))
			return &arduino.CompileResult{
				Success:   true,
				FQBN:      req.FQBN,
				SketchDir: req.SketchDir,
				BuildPath: req.BuildPath,
				Sections:  []arduino.SectionSize{{Name: "text", Size: 500, MaxSize: 10000}},
			}, nil
		}
		h.cli.uploadFn = func(_ context.Context, req arduino.UploadRequest) (*arduino.UploadResult, error) {
			uploadInputDir = req.InputDir
			// Provide a fresh openable port for resumed monitor reader with post-upload boot logs.
			h.opener.mu.Lock()
			h.opener.ports[strings.ToUpper(p)] = newPipeSerialPort("rst:0x1 (POWERON)\nBOOT_OK\n")
			h.opener.mu.Unlock()
			return &arduino.UploadResult{Success: true, FQBN: req.FQBN, Port: req.Port}, nil
		}

		out, err := h.svc.SketchUpload(context.Background(), UploadInput{
			SketchPath:   h.sketchDir,
			InputDir:     newBuildDir,
			Port:         p,
			FQBN:         "esp32:esp32:esp32",
			CompileFirst: true,
			WaitBootMS:   1500,
		})
		if err != nil {
			t.Fatalf("SketchUpload error = %v", err)
		}
		if compileState != domain.PortStateMonitoring {
			t.Fatalf("monitor state during compile = %q, want %q", compileState, domain.PortStateMonitoring)
		}
		if out.Compile == nil || !out.Compile.Success {
			t.Fatalf("expected successful Compile output, got %+v", out.Compile)
		}
		if uploadInputDir != out.Compile.BuildPath {
			t.Fatalf("upload InputDir = %q, want compiled BuildPath %q", uploadInputDir, out.Compile.BuildPath)
		}
		if !out.Resumed {
			t.Fatalf("expected Resumed=true, got %+v", out)
		}
		if len(out.BootLogs) == 0 {
			t.Fatalf("expected post-upload boot logs, got empty")
		}
		for _, entry := range out.BootLogs {
			if strings.Contains(entry.Text, "old-line") {
				t.Fatalf("pre-upload line leaked into BootLogs: %+v", out.BootLogs)
			}
		}
	})

	t.Run("failed compile_first aborts without calling Upload", func(t *testing.T) {
		h := newTestHarness(t)
		var uploadCalls atomic.Int32
		h.cli.compileFn = func(_ context.Context, req arduino.CompileRequest) (*arduino.CompileResult, error) {
			return &arduino.CompileResult{
				Success:     false,
				FQBN:        req.FQBN,
				SketchDir:   req.SketchDir,
				BuildPath:   req.BuildPath,
				CompilerErr: "syntax error",
			}, nil
		}
		h.cli.uploadFn = func(context.Context, arduino.UploadRequest) (*arduino.UploadResult, error) {
			uploadCalls.Add(1)
			return &arduino.UploadResult{Success: true}, nil
		}

		_, err := h.svc.SketchUpload(context.Background(), UploadInput{
			SketchPath:   h.sketchDir,
			Port:         validPort(),
			FQBN:         "esp32:esp32:esp32",
			CompileFirst: true,
		})
		if !domain.IsCode(err, domain.ErrCompileFailed) {
			t.Fatalf("err = %v, want COMPILE_FAILED", err)
		}
		if uploadCalls.Load() != 0 {
			t.Fatalf("Upload called %d times, want 0", uploadCalls.Load())
		}
	})

	t.Run("wait_boot_ms when monitor was not active succeeds cleanly without BootLogs", func(t *testing.T) {
		h := newTestHarness(t)
		out, err := h.svc.SketchUpload(context.Background(), UploadInput{
			SketchPath: h.sketchDir,
			Port:       validPort(),
			FQBN:       "esp32:esp32:esp32",
			WaitBootMS: 500,
		})
		if err != nil {
			t.Fatalf("SketchUpload error = %v", err)
		}
		if !out.Success || out.Resumed || len(out.BootLogs) != 0 {
			t.Fatalf("unexpected output: %+v", out)
		}
	})

	t.Run("wait_boot_ms excludes pre-upload lines when resumed on re-enumerated port", func(t *testing.T) {
		h := newTestHarness(t)
		p1, p2 := validPortPair()
		realSerial := serialmon.NewPortCoordinator(
			h.opener,
			serialmon.WithReleaseGrace(0),
			serialmon.WithPostResetSettle(0),
			serialmon.WithResumeBackoff([]time.Duration{0}),
		)
		t.Cleanup(func() { _ = realSerial.CloseAll(context.Background()) })
		h.svc.serial = realSerial

		h.opener.ports[strings.ToUpper(p1)] = newPipeSerialPort("stale-pre-upload-1\nstale-pre-upload-2\n")
		if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p1}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if h.svc.serial.Status(p1).Buffer.TotalEntries >= 2 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		h.cli.uploadFn = func(_ context.Context, req arduino.UploadRequest) (*arduino.UploadResult, error) {
			h.opener.mu.Lock()
			h.opener.ports[strings.ToUpper(p2)] = newPipeSerialPort("post-reenum-boot\n")
			h.opener.mu.Unlock()
			return &arduino.UploadResult{
				Success:           true,
				FQBN:              req.FQBN,
				Port:              req.Port,
				UpdatedUploadPort: p2,
			}, nil
		}

		out, err := h.svc.SketchUpload(context.Background(), UploadInput{
			SketchPath: h.sketchDir,
			Port:       p1,
			FQBN:       "esp32:esp32:esp32s3",
			WaitBootMS: 1500,
		})
		if err != nil {
			t.Fatalf("SketchUpload error = %v", err)
		}
		if !out.Resumed || !strings.EqualFold(out.ResumedPort, p2) {
			t.Fatalf("expected Resumed=true on %q, got resumed=%v port=%q", p2, out.Resumed, out.ResumedPort)
		}
		if len(out.BootLogs) == 0 {
			t.Fatalf("expected post-upload boot logs on re-enumerated port, got empty")
		}
		foundPost := false
		for _, entry := range out.BootLogs {
			if strings.Contains(entry.Text, "stale-pre-upload") {
				t.Fatalf("stale pre-upload entry leaked into BootLogs on re-enumeration: %+v", out.BootLogs)
			}
			if strings.Contains(entry.Text, "post-reenum-boot") {
				foundPost = true
			}
		}
		if !foundPost {
			t.Fatalf("expected post-reenum-boot in BootLogs, got %+v", out.BootLogs)
		}
	})
}

func TestCrashDecode_ParseOnlyMode(t *testing.T) {
	crashFixturePath := filepath.Join("..", "..", "testdata", "crashes", "esp32_xtensa_load_prohibited.txt")
	rawCrash, err := os.ReadFile(crashFixturePath)
	if err != nil {
		t.Fatalf("read crash fixture: %v", err)
	}

	t.Run("omitted sketch_path with raw crash log parses without calling decoder", func(t *testing.T) {
		h := newTestHarness(t)
		dec := &fakeCrashDecoder{err: domain.NewError(domain.ErrInternal, "must not be called", "")}
		h.svc.crash = dec

		out, err := h.svc.CrashDecode(context.Background(), CrashDecodeInput{
			CrashLog: string(rawCrash),
		})
		if err != nil {
			t.Fatalf("CrashDecode error = %v", err)
		}
		if out.Source != "raw" || out.Symbolicated {
			t.Fatalf("unexpected output: source=%q symbolicated=%v", out.Source, out.Symbolicated)
		}
		if out.Hint == "" {
			t.Fatalf("expected non-empty Hint in parse-only mode")
		}
		if out.Crash.Type != crash.CrashTypeGuruMeditation || len(out.Crash.Addresses) == 0 {
			t.Fatalf("expected parsed Guru Meditation crash with addresses, got %+v", out.Crash)
		}
		if dec.lastReq.CrashLog != "" {
			t.Fatalf("fakeCrashDecoder.Decode must not be called in parse-only mode")
		}
	})

	t.Run("omitted sketch_path with serial_buffer parses without calling decoder", func(t *testing.T) {
		h := newTestHarness(t)
		dec := &fakeCrashDecoder{err: domain.NewError(domain.ErrInternal, "must not be called", "")}
		h.svc.crash = dec
		p := validPort()
		h.opener.ports[strings.ToUpper(p)] = newPipeSerialPort(string(rawCrash))
		if _, err := h.svc.SerialMonitorStart(context.Background(), SerialStartInput{Port: p}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if h.svc.serial.Status(p).Buffer.TotalEntries >= 2 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		out, err := h.svc.CrashDecode(context.Background(), CrashDecodeInput{
			Port: p,
		})
		if err != nil {
			t.Fatalf("CrashDecode error = %v", err)
		}
		if out.Source != "serial_buffer" || out.Symbolicated || out.Hint == "" {
			t.Fatalf("unexpected output: %+v", out)
		}
		if out.Crash.Type != crash.CrashTypeGuruMeditation || len(out.Crash.Addresses) == 0 {
			t.Fatalf("expected parsed crash from serial_buffer, got %+v", out.Crash)
		}
		if dec.lastReq.CrashLog != "" {
			t.Fatalf("fakeCrashDecoder.Decode must not be called in parse-only mode")
		}
	})

	t.Run("build_path or elf_path without sketch_path rejected with VALIDATION_ERROR", func(t *testing.T) {
		h := newTestHarness(t)
		for _, in := range []CrashDecodeInput{
			{CrashLog: string(rawCrash), BuildPath: "build"},
			{CrashLog: string(rawCrash), ELFPath: "build/a.elf"},
		} {
			if _, err := h.svc.CrashDecode(context.Background(), in); !domain.IsCode(err, domain.ErrValidation) {
				t.Fatalf("in=%+v err=%v, want VALIDATION_ERROR", in, err)
			}
		}
	})
}
