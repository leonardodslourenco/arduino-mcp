//go:build windows

package artifacts_test

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

func createTestJunction(linkPath, targetPath string) error {
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return err
	}
	if err := os.Mkdir(linkPath, 0o755); err != nil {
		return err
	}
	linkPtr, err := syscall.UTF16PtrFromString(linkPath)
	if err != nil {
		return err
	}
	const (
		fileFlagBackupSemantics   = 0x02000000
		fileFlagOpenReparsePoint  = 0x00200000
		fsctlSetReparsePoint      = 0x000900A4
		ioReparseTagMountPoint    = 0xA0000003
		reparseMountPointHdrBytes = 8
	)
	h, err := syscall.CreateFile(
		linkPtr,
		syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.OPEN_EXISTING,
		fileFlagBackupSemantics|fileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		_ = os.Remove(linkPath)
		return err
	}
	defer syscall.CloseHandle(h)

	subst := `\??\` + absTarget
	substUTF16 := utf16.Encode([]rune(subst))
	printUTF16 := utf16.Encode([]rune(absTarget))
	substLen := len(substUTF16) * 2
	printLen := len(printUTF16) * 2
	dataLen := reparseMountPointHdrBytes + substLen + 2 + printLen + 2
	buf := make([]byte, 8+dataLen)

	binary.LittleEndian.PutUint32(buf[0:4], ioReparseTagMountPoint)
	binary.LittleEndian.PutUint16(buf[4:6], uint16(dataLen))
	binary.LittleEndian.PutUint16(buf[8:10], 0)
	binary.LittleEndian.PutUint16(buf[10:12], uint16(substLen))
	binary.LittleEndian.PutUint16(buf[12:14], uint16(substLen+2))
	binary.LittleEndian.PutUint16(buf[14:16], uint16(printLen))

	off := 16
	for _, u := range substUTF16 {
		binary.LittleEndian.PutUint16(buf[off:off+2], u)
		off += 2
	}
	off += 2
	for _, u := range printUTF16 {
		binary.LittleEndian.PutUint16(buf[off:off+2], u)
		off += 2
	}

	var returned uint32
	if err := syscall.DeviceIoControl(h, fsctlSetReparsePoint, &buf[0], uint32(len(buf)), nil, 0, &returned, nil); err != nil {
		_ = os.Remove(linkPath)
		return err
	}
	return nil
}

func TestResolver_WindowsInSketchJunctionEscapeSkipped(t *testing.T) {
	guard, sketchDir, buildDir := setupSketchWorkspace(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "leaked.cpp"), []byte("int secret = 42;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	juncDir := filepath.Join(sketchDir, "junc-escape")
	if err := createTestJunction(juncDir, outside); err != nil {
		t.Fatalf("createTestJunction failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(juncDir) })

	resolver := artifacts.NewResolver(guard, nil, nil)
	manifest, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32",
	})
	if err != nil {
		t.Fatalf("RecordManifest failed: %v", err)
	}
	for _, src := range manifest.Sources {
		if filepath.Base(src.RelPath) == "leaked.cpp" {
			t.Fatalf("escaping in-sketch junction file should have been skipped, got %q", src.RelPath)
		}
	}
}

func TestResolver_WindowsInWorkspaceJunctionCycleSkipped(t *testing.T) {
	guard, sketchDir, buildDir := setupSketchWorkspace(t)

	loopDir := filepath.Join(sketchDir, "loop")
	if err := createTestJunction(loopDir, sketchDir); err != nil {
		t.Fatalf("createTestJunction(self-cycle) failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(loopDir) })

	// Also verify an in-workspace sibling directory junction is not descended into.
	siblingDir := filepath.Join(guard.Root(), "shared_lib")
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siblingDir, "shared.cpp"), []byte("int shared() { return 7; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	siblingLink := filepath.Join(sketchDir, "linked_shared")
	if err := createTestJunction(siblingLink, siblingDir); err != nil {
		t.Fatalf("createTestJunction(sibling) failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(siblingLink) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resolver := artifacts.NewResolver(guard, nil, nil)
	manifest, err := resolver.RecordManifest(ctx, artifacts.RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32",
	})
	if err != nil {
		t.Fatalf("RecordManifest failed with in-workspace junction cycle: %v", err)
	}
	if len(manifest.Sources) != 7 {
		t.Fatalf("len(manifest.Sources) = %d, want 7 (no duplicated cycle entries); got %+v", len(manifest.Sources), manifest.Sources)
	}
	for _, src := range manifest.Sources {
		if strings.HasPrefix(src.RelPath, "loop/") || src.RelPath == "loop" ||
			strings.HasPrefix(src.RelPath, "linked_shared/") || src.RelPath == "linked_shared" {
			t.Fatalf("junction entry should have been skipped, got %q", src.RelPath)
		}
	}

	res, err := resolver.Resolve(ctx, artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32",
	})
	if err != nil {
		t.Fatalf("Resolve failed with in-workspace junction cycle: %v", err)
	}
	if res.Freshness != artifacts.FreshnessFresh {
		t.Fatalf("expected fresh resolution, got %q", res.Freshness)
	}
}

func TestResolver_WindowsManifestJunctionRejected(t *testing.T) {
	guard, sketchDir, buildDir := setupSketchWorkspace(t)
	origBlink, err := os.ReadFile(filepath.Join(sketchDir, "blink.ino"))
	if err != nil {
		t.Fatal(err)
	}

	manifestLink := filepath.Join(buildDir, artifacts.ManifestFilename)
	if err := createTestJunction(manifestLink, sketchDir); err != nil {
		t.Fatalf("createTestJunction(manifest) failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(manifestLink) })

	resolver := artifacts.NewResolver(guard, nil, nil)
	if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("RecordManifest with junction at manifest path = %v, want ErrWorkspaceEscape", err)
	}

	afterBlink, err := os.ReadFile(filepath.Join(sketchDir, "blink.ino"))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBlink) != string(origBlink) {
		t.Fatalf("junction target contents modified unexpectedly")
	}

	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve with junction at manifest path = %v, want ErrWorkspaceEscape", err)
	}
}
