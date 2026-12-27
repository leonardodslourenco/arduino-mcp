package fsguard_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

func TestWorkspaceSet_ConstructionAndDedupe(t *testing.T) {
	r1 := t.TempDir()
	r2 := t.TempDir()

	if _, err := fsguard.NewWorkspaceSet(nil, fsguard.WorkspaceSourceFlag, true); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("empty roots = %v, want ErrValidation", err)
	}
	if _, err := fsguard.NewWorkspaceSet([]string{"  ", ""}, fsguard.WorkspaceSourceEnv, true); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("blank roots = %v, want ErrValidation", err)
	}
	missing := filepath.Join(r1, "does-not-exist")
	if _, err := fsguard.NewWorkspaceSet([]string{missing}, fsguard.WorkspaceSourceFlag, true); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("missing root = %v, want ErrValidation", err)
	}

	dupR1 := r1
	if runtime.GOOS == "windows" {
		dupR1 = strings.ToUpper(r1)
	}
	ws, err := fsguard.NewWorkspaceSet([]string{"", r1, "  " + r2 + "  ", dupR1}, fsguard.WorkspaceSourceFlag, true)
	if err != nil {
		t.Fatalf("NewWorkspaceSet failed: %v", err)
	}

	var _ fsguard.WorkspaceResolver = ws
	roots := ws.Roots()
	if len(roots) != 2 {
		t.Fatalf("len(Roots()) = %d, want 2 (%v)", len(roots), roots)
	}
	if ws.Root() != roots[0] {
		t.Fatalf("Root() = %q, want %q", ws.Root(), roots[0])
	}
	if ws.Source() != fsguard.WorkspaceSourceFlag {
		t.Fatalf("Source() = %q, want flag", ws.Source())
	}
	if !ws.IsPinned() {
		t.Fatalf("IsPinned() = false, want true")
	}
	// Mutating returned slice must not affect internal state.
	roots[0] = "tampered"
	if ws.Roots()[0] == "tampered" {
		t.Fatalf("Roots() did not return a defensive copy")
	}
}

func TestWorkspaceSet_ResolveOwnershipAndEscape(t *testing.T) {
	r1 := t.TempDir()
	r2 := t.TempDir()
	outside := t.TempDir()

	// Create sketches in r1 and r2, including same relative name for DefaultBuildPath hash check.
	s1 := filepath.Join(r1, "projects", "shared")
	s2 := filepath.Join(r2, "projects", "shared")
	onlyR2 := filepath.Join(r2, "only_r2")
	for _, dir := range []string{s1, s2, onlyR2} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fileInR1 := filepath.Join(r1, "conflict")
	if err := os.WriteFile(fileInR1, []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirInR2 := filepath.Join(r2, "conflict")
	if err := os.MkdirAll(dirInR2, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	ws, err := fsguard.NewWorkspaceSet([]string{r1, r2}, fsguard.WorkspaceSourceFlag, true)
	if err != nil {
		t.Fatal(err)
	}

	// Upfront validation checks.
	if _, err := ws.Resolve("x", fsguard.ResolveOpts{MustBeDir: true, MustBeFile: true}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("MustBeDir+MustBeFile = %v, want ErrValidation", err)
	}
	if _, err := ws.Resolve("", fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("empty path = %v, want ErrValidation", err)
	}
	if _, err := ws.Resolve("a\x00b", fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("control char path = %v, want ErrValidation", err)
	}
	if _, err := ws.Resolve(`\\server\share\x`, fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("UNC path = %v, want ErrWorkspaceEscape", err)
	}

	// Relative path with MustExist falls through r1 -> r2.
	gotOnlyR2, err := ws.Resolve("only_r2", fsguard.ResolveOpts{MustExist: true, MustBeDir: true})
	if err != nil {
		t.Fatalf("Resolve(only_r2) failed: %v", err)
	}
	if filepath.Base(gotOnlyR2) != "only_r2" || !strings.HasPrefix(strings.ToLower(gotOnlyR2), strings.ToLower(ws.Roots()[1])) {
		t.Fatalf("Resolve(only_r2) = %q, want under r2 %q", gotOnlyR2, ws.Roots()[1])
	}

	// Relative path with MustExist present in both roots selects r1 first.
	gotShared, err := ws.Resolve("projects/shared", fsguard.ResolveOpts{MustExist: true, MustBeDir: true})
	if err != nil {
		t.Fatalf("Resolve(projects/shared) failed: %v", err)
	}
	if !strings.HasPrefix(strings.ToLower(gotShared), strings.ToLower(ws.Roots()[0])) {
		t.Fatalf("Resolve(projects/shared) = %q, want under primary root %q", gotShared, ws.Roots()[0])
	}

	// Relative path missing from all roots returns ErrValidation wrapping os.ErrNotExist.
	_, err = ws.Resolve("no_such_dir", fsguard.ResolveOpts{MustExist: true})
	if !domain.IsCode(err, domain.ErrValidation) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Resolve(no_such_dir) = %v, want ErrValidation wrapping os.ErrNotExist", err)
	}

	// Relative path matching wrong type in r1 returns ErrValidation immediately (not fallthrough to r2).
	_, err = ws.Resolve("conflict", fsguard.ResolveOpts{MustBeDir: true})
	if !domain.IsCode(err, domain.ErrValidation) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Resolve(conflict, MustBeDir) = %v, want non-NotExist ErrValidation from r1", err)
	}

	// Relative path without MustExist/MustBeDir/MustBeFile strictly targets primary root r1.
	createdTarget, err := ws.Resolve("new_sketch/out.elf", fsguard.ResolveOpts{})
	if err != nil {
		t.Fatalf("Resolve(new_sketch/out.elf) failed: %v", err)
	}
	if !strings.HasPrefix(strings.ToLower(createdTarget), strings.ToLower(ws.Roots()[0])) {
		t.Fatalf("Resolve(new_sketch/out.elf) = %q, want under r1 %q", createdTarget, ws.Roots()[0])
	}

	// Absolute path in r2 resolves cleanly and reports r2 as owner.
	resolvedR2, err := ws.Resolve(s2, fsguard.ResolveOpts{MustExist: true, MustBeDir: true})
	if err != nil {
		t.Fatalf("Resolve(abs s2) failed: %v", err)
	}
	owner2, err := ws.OwningGuard(resolvedR2)
	if err != nil || owner2.Root() != ws.Roots()[1] {
		t.Fatalf("OwningGuard(s2) = (%v, %v), want root %q", owner2, err, ws.Roots()[1])
	}

	// Non-escape validation error on absolute path inside r2 is NOT masked as escape.
	_, err = ws.Resolve(resolvedR2, fsguard.ResolveOpts{MustBeFile: true})
	if !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("Resolve(s2 dir, MustBeFile) = %v, want ErrValidation", err)
	}

	// Escape error must NOT leak host workspace root paths.
	_, err = ws.Resolve(outsideFile, fsguard.ResolveOpts{})
	if !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(outsideFile) = %v, want ErrWorkspaceEscape", err)
	}
	if strings.Contains(err.Error(), ws.Roots()[0]) || strings.Contains(err.Error(), ws.Roots()[1]) {
		t.Fatalf("escape error leaked host workspace path: %v", err)
	}

	// DefaultBuildPath lands under each sketch's owning root (no collision!).
	bp1, err := fsguard.DefaultBuildPath(ws, s1)
	if err != nil {
		t.Fatalf("DefaultBuildPath(s1) failed: %v", err)
	}
	bp2, err := fsguard.DefaultBuildPath(ws, s2)
	if err != nil {
		t.Fatalf("DefaultBuildPath(s2) failed: %v", err)
	}
	sum := sha256.Sum256([]byte("projects/shared"))
	wantSuffix := filepath.Join(".arduino-mcp", "build", hex.EncodeToString(sum[:])[:16])
	if !strings.HasPrefix(strings.ToLower(bp1), strings.ToLower(ws.Roots()[0])) || !strings.HasSuffix(bp1, wantSuffix) {
		t.Fatalf("bp1 = %q, want prefix %q suffix %q", bp1, ws.Roots()[0], wantSuffix)
	}
	if !strings.HasPrefix(strings.ToLower(bp2), strings.ToLower(ws.Roots()[1])) || !strings.HasSuffix(bp2, wantSuffix) {
		t.Fatalf("bp2 = %q, want prefix %q suffix %q", bp2, ws.Roots()[1], wantSuffix)
	}
	if strings.EqualFold(bp1, bp2) {
		t.Fatalf("expected distinct build paths for distinct roots, both were %q", bp1)
	}
}

func TestWorkspaceSet_UpdateMCPRootsAndConcurrency(t *testing.T) {
	cwd := t.TempDir()
	r1 := t.TempDir()
	r2 := t.TempDir()
	missing := filepath.Join(r1, "missing-dir")

	// Pinned WorkspaceSet ignores UpdateMCPRoots.
	pinned, err := fsguard.NewWorkspaceSet([]string{cwd}, fsguard.WorkspaceSourceFlag, true)
	if err != nil {
		t.Fatal(err)
	}
	applied, skipped := pinned.UpdateMCPRoots([]string{r1, r2})
	if applied != 0 || skipped != 0 {
		t.Fatalf("pinned UpdateMCPRoots = (%d, %d), want (0, 0)", applied, skipped)
	}
	if len(pinned.Roots()) != 1 || pinned.Roots()[0] != pinned.Root() || pinned.Source() != fsguard.WorkspaceSourceFlag {
		t.Fatalf("pinned set mutated: roots=%v source=%q", pinned.Roots(), pinned.Source())
	}

	// Unpinned WorkspaceSet updates atomically, skips blanks/missing/bare roots, and deduplicates without incrementing skipped.
	unpinned, err := fsguard.NewWorkspaceSet([]string{cwd}, fsguard.WorkspaceSourceCWD, false)
	if err != nil {
		t.Fatal(err)
	}
	bareRoot := "/"
	if runtime.GOOS == "windows" {
		bareRoot = filepath.VolumeName(r1) + `\`
	}
	dupR1 := r1
	if runtime.GOOS == "windows" {
		dupR1 = strings.ToUpper(r1)
	}

	applied, skipped = unpinned.UpdateMCPRoots([]string{"", r1, missing, bareRoot, dupR1, r2})
	if applied != 2 || skipped != 3 {
		t.Fatalf("UpdateMCPRoots = (%d, %d), want (2, 3)", applied, skipped)
	}
	if unpinned.Source() != fsguard.WorkspaceSourceMCPRoots {
		t.Fatalf("Source() = %q, want mcp_roots", unpinned.Source())
	}
	if len(unpinned.Roots()) != 2 {
		t.Fatalf("Roots() = %v, want 2 roots", unpinned.Roots())
	}

	// All invalid/empty preserves existing roots and source.
	prevRoots := unpinned.Roots()
	applied, skipped = unpinned.UpdateMCPRoots([]string{"", missing, bareRoot})
	if applied != 0 || skipped != 3 {
		t.Fatalf("all-invalid UpdateMCPRoots = (%d, %d), want (0, 3)", applied, skipped)
	}
	if unpinned.Source() != fsguard.WorkspaceSourceMCPRoots || strings.Join(unpinned.Roots(), "|") != strings.Join(prevRoots, "|") {
		t.Fatalf("all-invalid update mutated state: roots=%v source=%q", unpinned.Roots(), unpinned.Source())
	}

	// Concurrent reads and updates must remain consistent and race-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				if id%2 == 0 {
					if j%2 == 0 {
						unpinned.UpdateMCPRoots([]string{r1})
					} else {
						unpinned.UpdateMCPRoots([]string{r1, r2})
					}
				} else {
					rs := unpinned.Roots()
					if len(rs) == 0 {
						t.Errorf("observed empty Roots()")
					}
					_ = unpinned.Root()
					_ = unpinned.Source()
					_, _ = unpinned.OwningGuard(r1)
				}
			}
		}(i)
	}
	wg.Wait()
}
