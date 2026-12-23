//go:build unix

package artifacts_test

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

func TestResolver_UnixManifestFIFORejectedWithoutBlocking(t *testing.T) {
	guard, sketchDir, buildDir := setupSketchWorkspace(t)
	fifoPath := filepath.Join(buildDir, artifacts.ManifestFilename)
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("Mkfifo failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resolver := artifacts.NewResolver(guard, nil, nil)
	if _, err := resolver.RecordManifest(ctx, artifacts.RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("RecordManifest with FIFO manifest = %v, want ErrValidation", err)
	}

	if _, err := resolver.Resolve(ctx, artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("Resolve with FIFO manifest = %v, want ErrValidation", err)
	}
}
