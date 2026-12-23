//go:build integration

package arduino_test

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/execx"
	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/fsguard"
)

func TestCLIAdapter_IntegrationRealCLI(t *testing.T) {
	if _, err := exec.LookPath("arduino-cli"); err != nil {
		t.Skip("arduino-cli not found on PATH; skipping integration test")
	}
	guard, err := fsguard.NewWorkspaceGuard(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	adapter := arduino.NewCLIAdapter(execx.NewOSRunner(nil), guard, "", nil)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	ver, err := adapter.Version(ctx)
	if err != nil {
		t.Fatalf("Version failed: %v", err)
	}
	if ver.VersionString == "" {
		t.Fatalf("expected non-empty arduino-cli version string")
	}

	cfg, err := adapter.ConfigDump(ctx)
	if err != nil {
		t.Fatalf("ConfigDump failed: %v", err)
	}
	if cfg.DataDir == "" {
		t.Fatalf("expected non-empty data directory from arduino-cli config dump")
	}

	if _, err := adapter.BoardList(ctx); err != nil {
		t.Fatalf("BoardList failed: %v", err)
	}
}
