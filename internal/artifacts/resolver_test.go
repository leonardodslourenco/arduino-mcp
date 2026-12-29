package artifacts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

type fixedClock struct {
	now time.Time
}

func (c fixedClock) Now() time.Time                         { return c.now }
func (c fixedClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func writeFakeELF(t *testing.T, path string, payload string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	content := append([]byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0}, []byte(payload)...)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func setupSketchWorkspace(t *testing.T) (*fsguard.WorkspaceGuard, string, string) {
	t.Helper()
	ws := t.TempDir()
	sketchDir := filepath.Join(ws, "sketches", "blink")
	buildDir := filepath.Join(ws, ".arduino-mcp", "build", "blink-build")

	files := map[string]string{
		"blink.ino":             "void setup() {}\nvoid loop() {}\n",
		"helper.cpp":            "int helper() { return 1; }\n",
		"helper.h":              "int helper();\n",
		"sub/boot.S":            ".global _start\n",
		"sketch.yaml":           "default_fqbn: esp32:esp32:esp32\n",
		"partitions.csv":        "nvs,data,nvs,0x9000,0x5000,\n",
		"boards.local.txt":      "esp32.menu.FlashSize=4M\n",
		"README.md":             "ignored markdown\n",
		".git/config":           "ignored git\n",
		"build/ignored.cpp":     "ignored build dir\n",
		".arduino-mcp/skip.ino": "ignored doctor dir\n",
	}
	for rel, data := range files {
		full := filepath.Join(sketchDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeFakeELF(t, filepath.Join(buildDir, "blink.ino.elf"), "v1-binary-payload")

	guard, err := fsguard.NewWorkspaceGuard(ws)
	if err != nil {
		t.Fatal(err)
	}
	return guard, sketchDir, buildDir
}

func TestResolver_RecordManifestAndFreshnessStates(t *testing.T) {
	guard, sketchDir, buildDir := setupSketchWorkspace(t)
	builtAt := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	resolver := artifacts.NewResolver(guard, nil, fixedClock{now: builtAt})

	manifest, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir:    sketchDir,
		BuildPath:    buildDir,
		FQBN:         "esp32:esp32:esp32s3",
		CompilerPath: `C:\Arduino15\packages\esp32\tools\esp-x32\2302\bin`,
	})
	if err != nil {
		t.Fatalf("RecordManifest failed: %v", err)
	}
	if manifest.SchemaVersion != 1 {
		t.Fatalf("SchemaVersion = %d, want 1", manifest.SchemaVersion)
	}
	if !manifest.BuiltAtUTC.Equal(builtAt) {
		t.Fatalf("BuiltAtUTC = %v, want %v", manifest.BuiltAtUTC, builtAt)
	}
	wantSources := []string{
		"blink.ino",
		"boards.local.txt",
		"helper.cpp",
		"helper.h",
		"partitions.csv",
		"sketch.yaml",
		"sub/boot.S",
	}
	gotSources := make([]string, 0, len(manifest.Sources))
	for _, s := range manifest.Sources {
		gotSources = append(gotSources, s.RelPath)
	}
	if !reflect.DeepEqual(gotSources, wantSources) {
		t.Fatalf("manifest sources = %v, want %v", gotSources, wantSources)
	}

	// Verify manifest persisted on disk.
	rawManifest, err := os.ReadFile(filepath.Join(buildDir, artifacts.ManifestFilename))
	if err != nil {
		t.Fatalf("manifest file missing: %v", err)
	}
	var diskManifest artifacts.BuildManifest
	if err := json.Unmarshal(rawManifest, &diskManifest); err != nil {
		t.Fatalf("manifest JSON invalid: %v", err)
	}

	// 1. Fresh
	res, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32s3",
	})
	if err != nil {
		t.Fatalf("Resolve(fresh) failed: %v", err)
	}
	if res.Freshness != artifacts.FreshnessFresh || res.Freshness.IsStale() {
		t.Fatalf("expected fresh, got %q", res.Freshness)
	}
	if res.CompilerPath != manifest.CompilerPath || res.ManifestFQBN != "esp32:esp32:esp32s3" {
		t.Fatalf("unexpected resolution metadata: %+v", res)
	}

	// 2. FQBN mismatch
	resFQBN, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32c3",
	})
	if err != nil {
		t.Fatalf("Resolve(fqbn mismatch) failed: %v", err)
	}
	if resFQBN.Freshness != artifacts.FreshnessStaleFQBNMismatch || !resFQBN.Freshness.IsStale() {
		t.Fatalf("expected stale_fqbn_mismatch, got %q", resFQBN.Freshness)
	}

	// 3. Sources modified / added / deleted
	if err := os.WriteFile(filepath.Join(sketchDir, "helper.cpp"), []byte("int helper() { return 2; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sketchDir, "added.hpp"), []byte("#pragma once\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(sketchDir, "sub", "boot.S")); err != nil {
		t.Fatal(err)
	}
	resStaleSrc, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
	})
	if err != nil {
		t.Fatalf("Resolve(stale sources) failed: %v", err)
	}
	if resStaleSrc.Freshness != artifacts.FreshnessStaleSourcesModified || !resStaleSrc.Freshness.IsStale() {
		t.Fatalf("expected stale_sources_modified, got %q", resStaleSrc.Freshness)
	}
	if !reflect.DeepEqual(resStaleSrc.ModifiedFiles, []string{"helper.cpp"}) ||
		!reflect.DeepEqual(resStaleSrc.AddedFiles, []string{"added.hpp"}) ||
		!reflect.DeepEqual(resStaleSrc.DeletedFiles, []string{"sub/boot.S"}) {
		t.Fatalf("unexpected diff lists: mod=%v add=%v del=%v", resStaleSrc.ModifiedFiles, resStaleSrc.AddedFiles, resStaleSrc.DeletedFiles)
	}

	// 4. ELF binary hash mismatch (checked before source diff)
	writeFakeELF(t, filepath.Join(buildDir, "blink.ino.elf"), "v2-different-binary")
	resStaleELF, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
	})
	if err != nil {
		t.Fatalf("Resolve(stale elf) failed: %v", err)
	}
	if resStaleELF.Freshness != artifacts.FreshnessStaleELFMismatch || !resStaleELF.Freshness.IsStale() {
		t.Fatalf("expected stale_elf_mismatch, got %q", resStaleELF.Freshness)
	}
}

func TestResolver_ExtraBuildRootsAndMtimeFallback(t *testing.T) {
	guard, sketchDir, _ := setupSketchWorkspace(t)
	extraDir := t.TempDir()
	elfPath := filepath.Join(extraDir, "blink.ino.elf")
	writeFakeELF(t, elfPath, "external-elf-payload")

	// Set ELF mtime newer than sketch sources.
	future := time.Now().Add(2 * time.Minute)
	if err := os.Chtimes(elfPath, future, future); err != nil {
		t.Fatal(err)
	}

	extraGuard, err := fsguard.NewReadOnlyRootGuard(extraDir)
	if err != nil {
		t.Fatal(err)
	}
	resolver := artifacts.NewResolver(guard, []*fsguard.ReadOnlyRootGuard{extraGuard}, nil)

	// RecordManifest must NEVER write outside WorkspaceGuard.
	if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: extraDir,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("RecordManifest on extra root = %v, want ErrWorkspaceEscape", err)
	}

	// Resolve without manifest -> unverified_mtime_only with warning.
	res, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: extraDir,
	})
	if err != nil {
		t.Fatalf("Resolve on extra root failed: %v", err)
	}
	if res.Freshness != artifacts.FreshnessUnverifiedMtimeOnly || res.Freshness.IsStale() {
		t.Fatalf("expected unverified_mtime_only, got %q", res.Freshness)
	}
	if res.Warning == "" {
		t.Fatalf("expected non-empty advisory warning for unverified_mtime_only")
	}

	// Make a sketch source newer than ELF -> stale_sources_modified.
	evenNewer := future.Add(2 * time.Minute)
	if err := os.Chtimes(filepath.Join(sketchDir, "blink.ino"), evenNewer, evenNewer); err != nil {
		t.Fatal(err)
	}
	resStale, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: extraDir,
	})
	if err != nil {
		t.Fatalf("Resolve after newer source failed: %v", err)
	}
	if resStale.Freshness != artifacts.FreshnessStaleSourcesModified || !reflect.DeepEqual(resStale.ModifiedFiles, []string{"blink.ino"}) {
		t.Fatalf("expected stale_sources_modified with blink.ino, got freshness=%q mod=%v", resStale.Freshness, resStale.ModifiedFiles)
	}

	// Unauthorized external directory (not in extraRoots) must fail with ErrWorkspaceEscape.
	unauthDir := t.TempDir()
	writeFakeELF(t, filepath.Join(unauthDir, "blink.ino.elf"), "unauth")
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: unauthDir,
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve on unauthorized external dir = %v, want ErrWorkspaceEscape", err)
	}
}

func TestResolver_ELFDiscoveryAndValidationErrors(t *testing.T) {
	guard, sketchDir, buildDir := setupSketchWorkspace(t)
	resolver := artifacts.NewResolver(guard, nil, nil)

	// Multiple ELFs: prefer <sketch>.ino.elf.
	writeFakeELF(t, filepath.Join(buildDir, "other.elf"), "other")
	res, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
	})
	if err != nil {
		t.Fatalf("Resolve with preferred <sketch>.ino.elf failed: %v", err)
	}
	if filepath.Base(res.ELFPath) != "blink.ino.elf" {
		t.Fatalf("selected %q, want blink.ino.elf", res.ELFPath)
	}

	// Ambiguous ELFs (neither matches sketch name).
	if err := os.Remove(filepath.Join(buildDir, "blink.ino.elf")); err != nil {
		t.Fatal(err)
	}
	writeFakeELF(t, filepath.Join(buildDir, "second.elf"), "second")
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ambiguous ELFs error = %v, want ErrValidation", err)
	}

	// Missing ELF.
	emptyBuild := filepath.Join(guard.Root(), ".arduino-mcp", "build", "empty")
	if err := os.MkdirAll(emptyBuild, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: emptyBuild,
	}); !domain.IsCode(err, domain.ErrELFNotFound) {
		t.Fatalf("empty build dir error = %v, want ErrELFNotFound", err)
	}

	// Invalid ELF magic header.
	badELF := filepath.Join(emptyBuild, "bad.elf")
	if err := os.WriteFile(badELF, []byte("NOT_AN_ELF_FILE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		ELFPath:   badELF,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("invalid ELF magic error = %v, want ErrValidation", err)
	}

	// Empty ELF file (0 bytes).
	zeroELF := filepath.Join(emptyBuild, "zero.elf")
	if err := os.WriteFile(zeroELF, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		ELFPath:   zeroELF,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("empty ELF error = %v, want ErrValidation", err)
	}

	// Oversized ELF (> 64 MiB).
	bigELF := filepath.Join(emptyBuild, "big.elf")
	writeFakeELF(t, bigELF, "hdr")
	if err := os.Truncate(bigELF, artifacts.MaxELFBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		ELFPath:   bigELF,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("oversized ELF error = %v, want ErrValidation", err)
	}

	// Corrupt manifest JSON -> ErrParseJSON.
	corruptBuild := filepath.Join(guard.Root(), ".arduino-mcp", "build", "corrupt")
	writeFakeELF(t, filepath.Join(corruptBuild, "blink.ino.elf"), "ok")
	if err := os.WriteFile(filepath.Join(corruptBuild, artifacts.ManifestFilename), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: corruptBuild,
	}); !domain.IsCode(err, domain.ErrParseJSON) {
		t.Fatalf("corrupt manifest error = %v, want ErrParseJSON", err)
	}
}

func TestResolver_DefaultBuildPathAndEscapingSymlinkSkipped(t *testing.T) {
	guard, sketchDir, _ := setupSketchWorkspace(t)
	defaultBuild, err := fsguard.DefaultBuildPath(guard, sketchDir)
	if err != nil {
		t.Fatal(err)
	}
	writeFakeELF(t, filepath.Join(defaultBuild, "blink.ino.elf"), "default-build-elf")

	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "leak.cpp")
	if err := os.WriteFile(outsideFile, []byte("int leaked = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outsideFile, filepath.Join(sketchDir, "leak.cpp"))

	resolver := artifacts.NewResolver(guard, nil, nil)
	manifest, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchDir,
		FQBN:      "esp32:esp32:esp32",
	})
	if err != nil {
		t.Fatalf("RecordManifest with default build path failed: %v", err)
	}
	for _, src := range manifest.Sources {
		if src.RelPath == "leak.cpp" {
			t.Fatalf("escaping symlink leak.cpp should have been skipped")
		}
	}

	res, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
	})
	if err != nil {
		t.Fatalf("Resolve with default build path failed: %v", err)
	}
	if res.Freshness != artifacts.FreshnessFresh || res.BuildPath != defaultBuild {
		t.Fatalf("unexpected default resolution: freshness=%q build=%q want=%q", res.Freshness, res.BuildPath, defaultBuild)
	}
}

func TestResolver_CrossRootELFAndBuildPath(t *testing.T) {
	guard, sketchDir, wsBuildDir := setupSketchWorkspace(t)
	extraDir := t.TempDir()
	extraELF := filepath.Join(extraDir, "blink.ino.elf")
	writeFakeELF(t, extraELF, "extra-root-elf")
	future := time.Now().Add(2 * time.Minute)
	if err := os.Chtimes(extraELF, future, future); err != nil {
		t.Fatal(err)
	}

	extraGuard, err := fsguard.NewReadOnlyRootGuard(extraDir)
	if err != nil {
		t.Fatal(err)
	}
	resolver := artifacts.NewResolver(guard, []*fsguard.ReadOnlyRootGuard{extraGuard}, nil)

	// Direction 1: ELFPath in extraRoot, BuildPath in workspace (with recorded manifest).
	if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: wsBuildDir,
		FQBN:      "esp32:esp32:esp32",
	}); err != nil {
		t.Fatalf("RecordManifest failed: %v", err)
	}
	res1, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		ELFPath:   extraELF,
		BuildPath: wsBuildDir,
	})
	if err != nil {
		t.Fatalf("Resolve(extra ELF + workspace BuildPath) failed: %v", err)
	}
	if res1.Freshness != artifacts.FreshnessStaleELFMismatch {
		t.Fatalf("expected stale_elf_mismatch against workspace manifest, got %q", res1.Freshness)
	}

	// Direction 2: ELFPath in workspace, BuildPath in extraRoot (no manifest -> mtime fallback).
	wsELF := filepath.Join(wsBuildDir, "blink.ino.elf")
	if err := os.Chtimes(wsELF, future, future); err != nil {
		t.Fatal(err)
	}
	res2, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		ELFPath:   wsELF,
		BuildPath: extraDir,
	})
	if err != nil {
		t.Fatalf("Resolve(workspace ELF + extra BuildPath) failed: %v", err)
	}
	if res2.Freshness != artifacts.FreshnessUnverifiedMtimeOnly {
		t.Fatalf("expected unverified_mtime_only when BuildPath in extraRoot has no manifest, got %q", res2.Freshness)
	}
}

func TestResolver_ManifestOverwriteAndMissingExplicitELF(t *testing.T) {
	guard, sketchDir, buildDir := setupSketchWorkspace(t)
	resolver := artifacts.NewResolver(guard, nil, nil)

	// Record initial manifest, then modify ELF & source and overwrite existing manifest atomically.
	if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32",
	}); err != nil {
		t.Fatalf("first RecordManifest failed: %v", err)
	}
	writeFakeELF(t, filepath.Join(buildDir, "blink.ino.elf"), "v2-updated-payload")
	if err := os.WriteFile(filepath.Join(sketchDir, "blink.ino"), []byte("void setup(){}\nvoid loop(){ delay(1); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32s3",
	}); err != nil {
		t.Fatalf("second RecordManifest (overwrite) failed: %v", err)
	}
	res, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		BuildPath: buildDir,
		FQBN:      "esp32:esp32:esp32s3",
	})
	if err != nil {
		t.Fatalf("Resolve after overwrite failed: %v", err)
	}
	if res.Freshness != artifacts.FreshnessFresh || res.ManifestFQBN != "esp32:esp32:esp32s3" {
		t.Fatalf("expected fresh with updated FQBN, got freshness=%q fqbn=%q", res.Freshness, res.ManifestFQBN)
	}

	// Explicit missing ELFPath inside workspace must return ErrELFNotFound (not ErrValidation).
	missingELF := filepath.Join(buildDir, "does-not-exist.elf")
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		ELFPath:   missingELF,
	}); !domain.IsCode(err, domain.ErrELFNotFound) {
		t.Fatalf("Resolve(missing explicit ELFPath) = %v, want ErrELFNotFound", err)
	}

	// Explicit ELFPath pointing to a directory must still return ErrValidation.
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		ELFPath:   buildDir,
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("Resolve(dir as ELFPath) = %v, want ErrValidation", err)
	}

	// Explicit ELFPath escaping workspace must still return ErrWorkspaceEscape.
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchDir,
		ELFPath:   "../outside.elf",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(escaped ELFPath) = %v, want ErrWorkspaceEscape", err)
	}
}

func TestResolver_SourceFileCapAndManifestWriteCap(t *testing.T) {
	t.Run("manifest payload exceeding maxManifestBytes rejected without writing temp files", func(t *testing.T) {
		guard, sketchDir, buildDir := setupSketchWorkspace(t)
		resolver := artifacts.NewResolver(guard, nil, nil)

		_, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
			SketchDir:    sketchDir,
			BuildPath:    buildDir,
			FQBN:         "esp32:esp32:esp32",
			CompilerPath: strings.Repeat("a", 4*1024*1024),
		})
		if !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("oversized manifest write error = %v, want ErrValidation", err)
		}
		if _, statErr := os.Stat(filepath.Join(buildDir, artifacts.ManifestFilename)); !os.IsNotExist(statErr) {
			t.Fatalf("manifest file must not be written when payload exceeds cap; statErr=%v", statErr)
		}
		entries, readErr := os.ReadDir(buildDir)
		if readErr != nil {
			t.Fatal(readErr)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".arduino-mcp-manifest-") {
				t.Fatalf("unexpected temporary manifest file left behind: %q", e.Name())
			}
		}
	})

	t.Run("sketch exceeding maxSourceFiles rejected with ErrValidation", func(t *testing.T) {
		if artifacts.DefaultMaxSourceFiles != 4096 {
			t.Fatalf("DefaultMaxSourceFiles = %d, want 4096", artifacts.DefaultMaxSourceFiles)
		}
		ws := t.TempDir()
		sketchDir := filepath.Join(ws, "huge-sketch")
		buildDir := filepath.Join(ws, ".arduino-mcp", "build", "huge")
		if err := os.MkdirAll(sketchDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFakeELF(t, filepath.Join(buildDir, "huge-sketch.ino.elf"), "elf-payload")

		// Create 17 tracked header files (> configured cap of 16).
		for i := 0; i < 17; i++ {
			p := filepath.Join(sketchDir, fmt.Sprintf("f%04d.h", i))
			if err := os.WriteFile(p, []byte("//\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		guard, err := fsguard.NewWorkspaceGuard(ws)
		if err != nil {
			t.Fatal(err)
		}
		resolver := artifacts.NewResolver(guard, nil, nil, artifacts.WithMaxSourceFiles(16))

		if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
			SketchDir: sketchDir,
			BuildPath: buildDir,
			FQBN:      "esp32:esp32:esp32",
		}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("RecordManifest(>16 source files) = %v, want ErrValidation", err)
		}

		if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
			SketchDir: sketchDir,
			BuildPath: buildDir,
		}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("Resolve(>16 source files) = %v, want ErrValidation", err)
		}
	})
}

func TestResolver_ManifestPathSafetyRejectsNonRegularAndSymlink(t *testing.T) {
	t.Run("directory at manifest path rejected by RecordManifest and Resolve", func(t *testing.T) {
		guard, sketchDir, buildDir := setupSketchWorkspace(t)
		manifestDir := filepath.Join(buildDir, artifacts.ManifestFilename)
		if err := os.Mkdir(manifestDir, 0o755); err != nil {
			t.Fatal(err)
		}

		resolver := artifacts.NewResolver(guard, nil, nil)
		if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
			SketchDir: sketchDir,
			BuildPath: buildDir,
			FQBN:      "esp32:esp32:esp32",
		}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("RecordManifest with directory at manifest path = %v, want ErrValidation", err)
		}

		if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
			SketchDir: sketchDir,
			BuildPath: buildDir,
		}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("Resolve with directory at manifest path = %v, want ErrValidation", err)
		}
	})

	t.Run("symlink at manifest path rejected without overwriting in-workspace target", func(t *testing.T) {
		guard, sketchDir, buildDir := setupSketchWorkspace(t)
		targetFile := filepath.Join(sketchDir, "blink.ino")
		origContent, err := os.ReadFile(targetFile)
		if err != nil {
			t.Fatal(err)
		}

		manifestLink := filepath.Join(buildDir, artifacts.ManifestFilename)
		if err := os.Symlink(targetFile, manifestLink); err != nil {
			t.Skipf("symlink creation not permitted in this environment: %v", err)
		}

		resolver := artifacts.NewResolver(guard, nil, nil)
		if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
			SketchDir: sketchDir,
			BuildPath: buildDir,
			FQBN:      "esp32:esp32:esp32",
		}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			t.Fatalf("RecordManifest with symlink manifest = %v, want ErrWorkspaceEscape", err)
		}

		afterContent, err := os.ReadFile(targetFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterContent) != string(origContent) {
			t.Fatalf("symlink target %q was modified! got %q, want %q", targetFile, string(afterContent), string(origContent))
		}

		if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
			SketchDir: sketchDir,
			BuildPath: buildDir,
		}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			t.Fatalf("Resolve with symlink manifest = %v, want ErrWorkspaceEscape", err)
		}
	})
}

func TestResolver_RootSketchDirAllowedWhileBuildPathRootRejected(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "root_blink")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"root_blink.ino":           "void setup() {}\nvoid loop() {}\n",
		"helper.h":                 "int helper();\n",
		".git/ignored.cpp":         "int git_ignored = 1;\n",
		".arduino-mcp/ignored.cpp": "int doctor_ignored = 1;\n",
	}
	for rel, data := range files {
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	guard, err := fsguard.NewWorkspaceGuard(ws)
	if err != nil {
		t.Fatal(err)
	}
	defaultBuild, err := fsguard.DefaultBuildPath(guard, guard.Root())
	if err != nil {
		t.Fatal(err)
	}
	// Place both root_blink.ino.elf and other.elf to verify discoverELF uses workspace folder name.
	writeFakeELF(t, filepath.Join(defaultBuild, "root_blink.ino.elf"), "root-sketch-elf")
	writeFakeELF(t, filepath.Join(defaultBuild, "other.elf"), "other-elf")

	resolver := artifacts.NewResolver(guard, nil, nil)

	// RecordManifest with SketchDir "." and default build path.
	manifest, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: ".",
		FQBN:      "esp32:esp32:esp32s3",
	})
	if err != nil {
		t.Fatalf("RecordManifest(SketchDir='.') failed: %v", err)
	}
	if manifest.SketchRelPath != "." {
		t.Fatalf("SketchRelPath = %q, want \".\"", manifest.SketchRelPath)
	}
	if manifest.ELFRelPath != "root_blink.ino.elf" {
		t.Fatalf("ELFRelPath = %q, want \"root_blink.ino.elf\"", manifest.ELFRelPath)
	}
	gotSources := make([]string, 0, len(manifest.Sources))
	for _, s := range manifest.Sources {
		gotSources = append(gotSources, s.RelPath)
	}
	wantSources := []string{"helper.h", "root_blink.ino"}
	if !reflect.DeepEqual(gotSources, wantSources) {
		t.Fatalf("root sketch sources = %v, want %v", gotSources, wantSources)
	}

	// Resolve with SketchDir "." and absolute workspace root both succeed as fresh.
	for _, sketchInput := range []string{".", guard.Root()} {
		res, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
			SketchDir: sketchInput,
			FQBN:      "esp32:esp32:esp32s3",
		})
		if err != nil {
			t.Fatalf("Resolve(SketchDir=%q) failed: %v", sketchInput, err)
		}
		if res.Freshness != artifacts.FreshnessFresh || res.BuildPath != defaultBuild || filepath.Base(res.ELFPath) != "root_blink.ino.elf" {
			t.Fatalf("Resolve(SketchDir=%q) unexpected result: %+v", sketchInput, res)
		}
	}

	// RecordManifest with explicit absolute workspace root as SketchDir also succeeds.
	if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: guard.Root(),
		FQBN:      "esp32:esp32:esp32s3",
	}); err != nil {
		t.Fatalf("RecordManifest(SketchDir=root) failed: %v", err)
	}

	// BuildPath resolving to workspace root MUST still be rejected.
	if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: ".",
		BuildPath: ".",
		FQBN:      "esp32:esp32:esp32s3",
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("RecordManifest(BuildPath='.') error = %v, want ErrValidation", err)
	}
}

func TestResolver_MultiRootWorkspaceSet(t *testing.T) {
	r1 := t.TempDir()
	r2 := t.TempDir()
	sketchInR2 := filepath.Join(r2, "sensor")
	if err := os.MkdirAll(sketchInR2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sketchInR2, "sensor.ino"), []byte("void setup(){}\nvoid loop(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wsSet, err := fsguard.NewWorkspaceSet([]string{r1, r2}, fsguard.WorkspaceSourceFlag, true)
	if err != nil {
		t.Fatal(err)
	}
	defaultBuild, err := fsguard.DefaultBuildPath(wsSet, sketchInR2)
	if err != nil {
		t.Fatal(err)
	}
	writeFakeELF(t, filepath.Join(defaultBuild, "sensor.ino.elf"), "sensor-elf-r2")

	resolver := artifacts.NewResolver(wsSet, nil, domain.RealClock{})
	manifest, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchInR2,
		FQBN:      "esp32:esp32:esp32",
	})
	if err != nil {
		t.Fatalf("RecordManifest(sketchInR2) failed: %v", err)
	}
	if manifest.SketchRelPath != "sensor" {
		t.Fatalf("SketchRelPath = %q, want sensor", manifest.SketchRelPath)
	}

	res, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: "sensor",
		FQBN:      "esp32:esp32:esp32",
	})
	if err != nil {
		t.Fatalf("Resolve(relative 'sensor' in r2) failed: %v", err)
	}
	if res.Freshness != artifacts.FreshnessFresh || res.BuildPath != defaultBuild {
		t.Fatalf("unexpected resolution: %+v", res)
	}
}

func TestResolver_MultiRootRejectsCrossRootSymlinkELF(t *testing.T) {
	r1 := t.TempDir()
	r2 := t.TempDir()

	otherELF := filepath.Join(r1, "other", "app.ino.elf")
	writeFakeELF(t, otherELF, "secret-r1-elf")

	sketchInR2 := filepath.Join(r2, "app")
	if err := os.MkdirAll(sketchInR2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sketchInR2, "app.ino"), []byte("void setup(){}\nvoid loop(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	buildInR2 := filepath.Join(r2, "build")
	if err := os.MkdirAll(buildInR2, 0o755); err != nil {
		t.Fatal(err)
	}
	symlinkELF := filepath.Join(buildInR2, "app.ino.elf")
	if err := os.Symlink(otherELF, symlinkELF); err != nil {
		t.Skipf("symlink creation not permitted in this environment: %v", err)
	}

	wsSet, err := fsguard.NewWorkspaceSet([]string{r1, r2}, fsguard.WorkspaceSourceFlag, true)
	if err != nil {
		t.Fatal(err)
	}
	resolver := artifacts.NewResolver(wsSet, nil, domain.RealClock{})

	// RecordManifest discovery must reject cross-root symlink ELF.
	if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchInR2,
		BuildPath: buildInR2,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("RecordManifest(discovery) = %v, want ErrWorkspaceEscape", err)
	}

	// RecordManifest explicit ELFPath must reject cross-root symlink ELF.
	if _, err := resolver.RecordManifest(context.Background(), artifacts.RecordManifestRequest{
		SketchDir: sketchInR2,
		BuildPath: buildInR2,
		ELFPath:   symlinkELF,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("RecordManifest(explicit ELFPath) = %v, want ErrWorkspaceEscape", err)
	}

	// Resolve with explicit BuildPath (discovery) must reject cross-root symlink ELF.
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchInR2,
		BuildPath: buildInR2,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(discovery) = %v, want ErrWorkspaceEscape", err)
	}

	// Resolve with explicit BuildPath and explicit ELFPath must reject cross-root symlink ELF.
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchInR2,
		BuildPath: buildInR2,
		ELFPath:   symlinkELF,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(explicit BuildPath+ELFPath) = %v, want ErrWorkspaceEscape", err)
	}

	// Resolve without BuildPath and explicit ELFPath must reject cross-root symlink ELF.
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: sketchInR2,
		ELFPath:   symlinkELF,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(explicit ELFPath only) = %v, want ErrWorkspaceEscape", err)
	}
}

func TestResolver_MultiRootRejectsAliasedParentCrossRootSymlinkELF(t *testing.T) {
	base := t.TempDir()
	realBase := filepath.Join(base, "real")
	aliasBase := filepath.Join(base, "alias")
	r1 := filepath.Join(realBase, "r1")
	r2 := filepath.Join(realBase, "r2")

	otherELF := filepath.Join(r1, "other", "app.ino.elf")
	writeFakeELF(t, otherELF, "secret-r1-elf")

	sketchInR2 := filepath.Join(r2, "sketch")
	if err := os.MkdirAll(sketchInR2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sketchInR2, "sketch.ino"), []byte("void setup(){}\nvoid loop(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	buildInR2 := filepath.Join(r2, "build")
	if err := os.MkdirAll(buildInR2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherELF, filepath.Join(buildInR2, "app.ino.elf")); err != nil {
		t.Skipf("symlink creation not permitted in this environment: %v", err)
	}
	if err := os.Symlink(realBase, aliasBase); err != nil {
		t.Skipf("directory symlink creation not permitted in this environment: %v", err)
	}

	subLinkDir := filepath.Join(r2, "sub_symlink_dir")
	if err := os.Symlink(filepath.Join(r1, "other"), subLinkDir); err != nil {
		t.Skipf("directory symlink creation not permitted in this environment: %v", err)
	}

	wsSet, err := fsguard.NewWorkspaceSet([]string{r1, r2}, fsguard.WorkspaceSourceFlag, true)
	if err != nil {
		t.Fatal(err)
	}
	resolver := artifacts.NewResolver(wsSet, nil, domain.RealClock{})

	aliasedSketch := filepath.Join(aliasBase, "r2", "sketch")
	aliasedBuild := filepath.Join(aliasBase, "r2", "build")
	aliasedELF := filepath.Join(aliasedBuild, "app.ino.elf")
	aliasedSubDirELF := filepath.Join(aliasBase, "r2", "sub_symlink_dir", "app.ino.elf")

	// 1. Resolve with aliased BuildPath and aliased leaf-symlink ELFPath must reject.
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: aliasedSketch,
		BuildPath: aliasedBuild,
		ELFPath:   aliasedELF,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(aliased BuildPath+ELFPath) = %v, want ErrWorkspaceEscape", err)
	}

	// 2. Resolve with empty BuildPath and aliased leaf-symlink ELFPath must reject.
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: aliasedSketch,
		ELFPath:   aliasedELF,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(aliased ELFPath only) = %v, want ErrWorkspaceEscape", err)
	}

	// 3. Resolve with aliased parent + cross-root symlinked subdirectory must reject.
	if _, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: aliasedSketch,
		BuildPath: aliasedBuild,
		ELFPath:   aliasedSubDirELF,
		FQBN:      "esp32:esp32:esp32",
	}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(aliased sub_symlink_dir ELFPath) = %v, want ErrWorkspaceEscape", err)
	}

	// 4. Legitimate non-symlink ELF in r1 via non-aliased path must still resolve cleanly.
	if res, err := resolver.Resolve(context.Background(), artifacts.ResolveELFRequest{
		SketchDir: aliasedSketch,
		ELFPath:   otherELF,
		FQBN:      "esp32:esp32:esp32",
	}); err != nil {
		t.Fatalf("Resolve(legitimate r1 ELFPath) unexpected error: %v", err)
	} else if res.ELFPath == "" {
		t.Fatalf("expected non-empty ELFPath for legitimate r1 ELF")
	}
}

func TestReadManifestFromRoot(t *testing.T) {
	ws := t.TempDir()
	buildDir := filepath.Join(ws, "build")
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	validJSON := `{"schema_version":1,"sketch_rel_path":"sketches/blink","fqbn":"esp32:esp32:esp32s3","elf_rel_path":"blink.ino.elf","elf_sha256":"abc123","elf_size_bytes":4096,"built_at_utc":"2026-12-29T00:00:00Z","sources":[]}`
	if err := os.WriteFile(filepath.Join(buildDir, artifacts.ManifestFilename), []byte(validJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	m, err := artifacts.ReadManifestFromRoot(root, filepath.Join("build", artifacts.ManifestFilename))
	if err != nil {
		t.Fatalf("ReadManifestFromRoot() unexpected error: %v", err)
	}
	if m.SketchRelPath != "sketches/blink" || m.FQBN != "esp32:esp32:esp32s3" {
		t.Fatalf("unexpected manifest: %+v", m)
	}

	if _, err := artifacts.ReadManifestFromRoot(nil, artifacts.ManifestFilename); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadManifestFromRoot(nil) err = %v, want ErrValidation", err)
	}
	if _, err := artifacts.ReadManifestFromRoot(root, ""); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadManifestFromRoot(empty) err = %v, want ErrValidation", err)
	}
	if _, err := artifacts.ReadManifestFromRoot(root, "missing.json"); !os.IsNotExist(err) && !strings.Contains(strings.ToLower(err.Error()), "not exist") && !strings.Contains(strings.ToLower(err.Error()), "cannot find") {
		t.Fatalf("ReadManifestFromRoot(missing) err = %v, want os.ErrNotExist", err)
	}
	if _, err := artifacts.ReadManifestFromRoot(root, filepath.Join("..", "outside.json")); err == nil {
		t.Fatalf("ReadManifestFromRoot(traversal) succeeded, want error")
	}
	dirPath := filepath.Join(ws, "dir.json")
	if err := os.MkdirAll(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := artifacts.ReadManifestFromRoot(root, "dir.json"); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadManifestFromRoot(dir) err = %v, want ErrValidation", err)
	}
	outside := t.TempDir()
	extFile := filepath.Join(outside, "ext.json")
	if err := os.WriteFile(extFile, []byte(validJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(ws, "link.json")
	if err := os.Symlink(extFile, linkPath); err == nil {
		if _, err := artifacts.ReadManifestFromRoot(root, "link.json"); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			t.Fatalf("ReadManifestFromRoot(symlink) err = %v, want ErrWorkspaceEscape", err)
		}
	}
}
