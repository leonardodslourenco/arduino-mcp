//go:build integration

package arduino_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

const integrationAVRFQBN = "arduino:avr:uno"

func hasInstalledCore(cores []arduino.InstalledCore, coreID string) bool {
	for _, c := range cores {
		if strings.EqualFold(c.ID, coreID) {
			return true
		}
	}
	return false
}

func TestCLIAdapter_IntegrationRealCLI(t *testing.T) {
	if _, err := exec.LookPath("arduino-cli"); err != nil {
		t.Skip("arduino-cli not found on PATH; skipping integration test")
	}

	wsRoot := t.TempDir()
	guard, err := fsguard.NewWorkspaceGuard(wsRoot)
	if err != nil {
		t.Fatal(err)
	}
	adapter := arduino.NewCLIAdapter(execx.NewOSRunner(nil), guard, "", nil)

	queryCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	ver, err := adapter.Version(queryCtx)
	if err != nil {
		t.Fatalf("Version failed: %v", err)
	}
	if strings.TrimSpace(ver.VersionString) == "" {
		t.Fatalf("expected non-empty arduino-cli version string")
	}
	t.Logf("arduino-cli version: %s", ver.VersionString)

	cfg, err := adapter.ConfigDump(queryCtx)
	if err != nil {
		t.Fatalf("ConfigDump failed: %v", err)
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		t.Fatalf("expected non-empty data directory from arduino-cli config dump")
	}
	t.Logf("data dir: %s", cfg.DataDir)

	cores, err := adapter.CoreList(queryCtx)
	if err != nil {
		t.Fatalf("CoreList failed: %v", err)
	}
	t.Logf("installed cores: %d", len(cores))

	ports, err := adapter.BoardList(queryCtx)
	if err != nil {
		t.Fatalf("BoardList failed: %v", err)
	}
	t.Logf("detected ports: %d", len(ports))

	boards, err := adapter.BoardListAll(queryCtx, arduino.BoardListAllRequest{})
	if err != nil {
		t.Fatalf("BoardListAll failed: %v", err)
	}
	t.Logf("available boards: %d", len(boards))

	libs, err := adapter.LibList(queryCtx, arduino.LibListRequest{All: true})
	if err != nil {
		t.Fatalf("LibList failed: %v", err)
	}
	t.Logf("installed libraries (all=true): %d", len(libs))

	t.Run("AVRBoardDetailsAndCompile", func(t *testing.T) {
		if !hasInstalledCore(cores, "arduino:avr") {
			t.Skip("arduino:avr core not installed; skipping BoardDetails and AVR Compile subtest")
		}
		if len(boards) == 0 {
			t.Fatalf("expected non-empty BoardListAll output when arduino:avr is installed")
		}

		detCtx, detCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer detCancel()

		details, err := adapter.BoardDetails(detCtx, integrationAVRFQBN)
		if err != nil {
			t.Fatalf("BoardDetails(%q) failed: %v", integrationAVRFQBN, err)
		}
		if details == nil || details.FQBN == "" || details.Name == "" {
			t.Fatalf("expected non-empty BoardDetails for %q, got %+v", integrationAVRFQBN, details)
		}
		t.Logf("board details: %s (%s)", details.Name, details.FQBN)

		sketchDir := filepath.Join(wsRoot, "BlinkIntegration")
		buildDir := filepath.Join(wsRoot, "build-avr")
		if err := os.MkdirAll(sketchDir, 0o755); err != nil {
			t.Fatalf("mkdir sketch dir: %v", err)
		}
		sketchCode := `void setup() {
  pinMode(LED_BUILTIN, OUTPUT);
}

void loop() {
  digitalWrite(LED_BUILTIN, HIGH);
  delay(100);
  digitalWrite(LED_BUILTIN, LOW);
  delay(100);
}
`
		sketchFile := filepath.Join(sketchDir, "BlinkIntegration.ino")
		if err := os.WriteFile(sketchFile, []byte(sketchCode), 0o600); err != nil {
			t.Fatalf("write sketch: %v", err)
		}

		compileCtx, compileCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer compileCancel()

		res, err := adapter.Compile(compileCtx, arduino.CompileRequest{
			SketchDir: sketchDir,
			FQBN:      integrationAVRFQBN,
			BuildPath: buildDir,
			Timeout:   2 * time.Minute,
		})
		if err != nil {
			t.Fatalf("Compile failed: %v", err)
		}
		if !res.Success {
			t.Fatalf("Compile returned success=false: stdout=%s stderr=%s", res.CompilerOut, res.CompilerErr)
		}

		elfPath := filepath.Join(buildDir, "BlinkIntegration.ino.elf")
		fi, err := os.Stat(elfPath)
		if err != nil {
			t.Fatalf("expected compiled ELF at %q: %v", elfPath, err)
		}
		if fi.Size() == 0 {
			t.Fatalf("expected non-empty compiled ELF at %q", elfPath)
		}
		t.Logf("compiled AVR ELF: %s (%d bytes)", elfPath, fi.Size())
	})
}
