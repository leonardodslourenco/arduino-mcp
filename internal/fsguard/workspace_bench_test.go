package fsguard

import (
	"os"
	"path/filepath"
	"testing"
)

func setupBenchWorkspace(b *testing.B) (*WorkspaceGuard, string, string) {
	b.Helper()
	root := b.TempDir()
	nestedDir := filepath.Join(root, "sketches", "sensor", "src", "drivers")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		b.Fatalf("mkdir nested: %v", err)
	}
	target := filepath.Join(nestedDir, "i2c.cpp")
	if err := os.WriteFile(target, []byte("// driver\n"), 0o644); err != nil {
		b.Fatalf("write target: %v", err)
	}
	guard, err := NewWorkspaceGuard(root)
	if err != nil {
		b.Fatalf("NewWorkspaceGuard: %v", err)
	}
	return guard, target, filepath.Join("sketches", "sensor", "src", "drivers", "i2c.cpp")
}

func BenchmarkWorkspaceGuard_ResolveRelative(b *testing.B) {
	guard, _, rel := setupBenchWorkspace(b)
	opts := ResolveOpts{MustExist: true, MustBeFile: true}
	var res string
	var err error
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err = guard.Resolve(rel, opts)
		if err != nil {
			b.Fatal(err)
		}
	}
	_ = res
}

func BenchmarkWorkspaceGuard_ResolveAbsoluteInRoot(b *testing.B) {
	guard, abs, _ := setupBenchWorkspace(b)
	// Use canonical root + relative path so it matches canonicalRoot prefix.
	absCanonical := filepath.Join(guard.Root(), "sketches", "sensor", "src", "drivers", "i2c.cpp")
	_ = abs
	opts := ResolveOpts{MustExist: true, MustBeFile: true}
	var res string
	var err error
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err = guard.Resolve(absCanonical, opts)
		if err != nil {
			b.Fatal(err)
		}
	}
	_ = res
}

func BenchmarkWorkspaceGuard_ResolveNonExistentNested(b *testing.B) {
	guard, _, _ := setupBenchWorkspace(b)
	target := filepath.Join(guard.Root(), "sketches", "sensor", "build", "esp32", "cache", "objects", "main.cpp.o")
	opts := ResolveOpts{}
	var res string
	var err error
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err = guard.Resolve(target, opts)
		if err != nil {
			b.Fatal(err)
		}
	}
	_ = res
}
