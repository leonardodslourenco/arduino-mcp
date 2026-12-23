package artifacts

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

type benchClock struct{ t time.Time }

func (c benchClock) Now() time.Time                       { return c.t }
func (c benchClock) After(time.Duration) <-chan time.Time { return nil }

func makeBenchELFPayload(size int, seed byte) []byte {
	buf := make([]byte, size)
	copy(buf, []byte{0x7f, 'E', 'L', 'F'})
	for i := 4; i < len(buf); i++ {
		buf[i] = byte(i) ^ seed
	}
	return buf
}

func setupBenchResolverEnv(b *testing.B, numFiles int) (*Resolver, string, string, string) {
	b.Helper()
	root := b.TempDir()
	ws, err := fsguard.NewWorkspaceGuard(root)
	if err != nil {
		b.Fatalf("NewWorkspaceGuard: %v", err)
	}
	sketchDir := filepath.Join(root, "sketch")
	buildDir := filepath.Join(root, "build")
	if err := os.MkdirAll(sketchDir, 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		b.Fatal(err)
	}
	srcBody := bytes.Repeat([]byte("// sample firmware source line\n"), 64)
	for i := 0; i < numFiles; i++ {
		ext := ".cpp"
		if i == 0 {
			ext = ".ino"
		} else if i%2 == 0 {
			ext = ".h"
		}
		name := fmt.Sprintf("module_%03d%s", i, ext)
		p := filepath.Join(sketchDir, name)
		if err := os.WriteFile(p, srcBody, 0o644); err != nil {
			b.Fatal(err)
		}
		past := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
		_ = os.Chtimes(p, past, past)
	}
	elfPath := filepath.Join(buildDir, "sketch.ino.elf")
	if err := os.WriteFile(elfPath, makeBenchELFPayload(64*1024, 0x33), 0o644); err != nil {
		b.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(elfPath, now, now)

	resolver := NewResolver(ws, nil, benchClock{t: now})
	return resolver, sketchDir, buildDir, elfPath
}

func BenchmarkResolver_ResolveFresh(b *testing.B) {
	ctx := context.Background()
	resolver, sketchDir, buildDir, elfPath := setupBenchResolverEnv(b, 50)
	if _, err := resolver.RecordManifest(ctx, RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		ELFPath:   elfPath,
		FQBN:      "esp32:esp32:esp32",
	}); err != nil {
		b.Fatal(err)
	}
	req := ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		ELFPath:   elfPath,
		FQBN:      "esp32:esp32:esp32",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := resolver.Resolve(ctx, req)
		if err != nil {
			b.Fatal(err)
		}
		if res.Freshness != FreshnessFresh {
			b.Fatalf("expected fresh, got %s", res.Freshness)
		}
	}
}

func BenchmarkResolver_ResolveMtimeOnly(b *testing.B) {
	ctx := context.Background()
	resolver, sketchDir, buildDir, elfPath := setupBenchResolverEnv(b, 50)
	req := ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		ELFPath:   elfPath,
		FQBN:      "esp32:esp32:esp32",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := resolver.Resolve(ctx, req)
		if err != nil {
			b.Fatal(err)
		}
		if res.Freshness != FreshnessUnverifiedMtimeOnly {
			b.Fatalf("expected unverified_mtime_only, got %s", res.Freshness)
		}
	}
}

func BenchmarkResolver_ResolveStaleELF(b *testing.B) {
	ctx := context.Background()
	resolver, sketchDir, buildDir, elfPath := setupBenchResolverEnv(b, 50)
	if _, err := resolver.RecordManifest(ctx, RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		ELFPath:   elfPath,
		FQBN:      "esp32:esp32:esp32",
	}); err != nil {
		b.Fatal(err)
	}
	// Mutate ELF so ELFSHA256 mismatches the recorded manifest.
	if err := os.WriteFile(elfPath, makeBenchELFPayload(64*1024, 0x77), 0o644); err != nil {
		b.Fatal(err)
	}
	req := ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		ELFPath:   elfPath,
		FQBN:      "esp32:esp32:esp32",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := resolver.Resolve(ctx, req)
		if err != nil {
			b.Fatal(err)
		}
		if res.Freshness != FreshnessStaleELFMismatch {
			b.Fatalf("expected stale_elf_mismatch, got %s", res.Freshness)
		}
	}
}

func BenchmarkResolver_RecordManifest200Files(b *testing.B) {
	ctx := context.Background()
	resolver, sketchDir, buildDir, elfPath := setupBenchResolverEnv(b, 200)
	req := RecordManifestRequest{
		SketchDir:    sketchDir,
		BuildPath:    buildDir,
		ELFPath:      elfPath,
		FQBN:         "esp32:esp32:esp32",
		CompilerPath: "esp32/tools/esp-x32/2405/bin",
	}
	var m *BuildManifest
	var err error
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m, err = resolver.RecordManifest(ctx, req)
		if err != nil {
			b.Fatal(err)
		}
	}
	_ = m
	var _ domain.Clock = benchClock{}
}
