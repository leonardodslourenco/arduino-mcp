package fsguard_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

func TestWorkspaceGuard_BasicResolveAndRel(t *testing.T) {
	root := t.TempDir()
	sketchDir := filepath.Join(root, "sketches", "blink")
	if err := os.MkdirAll(sketchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sketchFile := filepath.Join(sketchDir, "blink.ino")
	if err := os.WriteFile(sketchFile, []byte("void setup(){}\nvoid loop(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	guard, err := fsguard.NewWorkspaceGuard(root)
	if err != nil {
		t.Fatalf("NewWorkspaceGuard failed: %v", err)
	}

	gotDir, err := guard.Resolve("sketches/blink", fsguard.ResolveOpts{MustExist: true, MustBeDir: true})
	if err != nil {
		t.Fatalf("Resolve existing dir failed: %v", err)
	}
	rel, err := guard.Rel(gotDir)
	if err != nil {
		t.Fatalf("Rel failed: %v", err)
	}
	if filepath.ToSlash(rel) != "sketches/blink" {
		t.Fatalf("Rel = %q, want sketches/blink", rel)
	}

	gotFile, err := guard.Resolve(sketchFile, fsguard.ResolveOpts{MustExist: true, MustBeFile: true})
	if err != nil {
		t.Fatalf("Resolve existing file failed: %v", err)
	}
	if filepath.Base(gotFile) != "blink.ino" {
		t.Fatalf("unexpected resolved file: %q", gotFile)
	}

	// Non-existent nested path allowed when MustExist is false.
	newOut, err := guard.Resolve(".arduino-mcp/build/abc123/blink.ino.elf", fsguard.ResolveOpts{})
	if err != nil {
		t.Fatalf("Resolve non-existent nested path failed: %v", err)
	}
	if !strings.HasPrefix(strings.ToLower(newOut), strings.ToLower(guard.Root())) {
		t.Fatalf("resolved path %q not under root %q", newOut, guard.Root())
	}

	// AllowRoot enforcement.
	if _, err := guard.Resolve(".", fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("Resolve('.') without AllowRoot = %v, want ErrValidation", err)
	}
	rootResolved, err := guard.Resolve(".", fsguard.ResolveOpts{AllowRoot: true, MustBeDir: true})
	if err != nil || rootResolved != guard.Root() {
		t.Fatalf("Resolve('.') with AllowRoot = (%q, %v), want (%q, nil)", rootResolved, err, guard.Root())
	}

	// Type and existence checks.
	if _, err := guard.Resolve("sketches/blink", fsguard.ResolveOpts{MustBeFile: true}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("dir resolved with MustBeFile = %v, want ErrValidation", err)
	}
	if _, err := guard.Resolve("sketches/blink/blink.ino", fsguard.ResolveOpts{MustBeDir: true}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("file resolved with MustBeDir = %v, want ErrValidation", err)
	}
	if _, err := guard.Resolve("sketches/missing", fsguard.ResolveOpts{MustExist: true}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("missing path with MustExist = %v, want ErrValidation", err)
	}
	if _, err := guard.Resolve("sketches/blink", fsguard.ResolveOpts{MustBeDir: true, MustBeFile: true}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("conflicting MustBeDir+MustBeFile = %v, want ErrValidation", err)
	}
}

func TestWorkspaceGuard_RejectsEscapesAndMalformedPaths(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "ws")
	sibling := filepath.Join(parent, "ws-evil")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	siblingFile := filepath.Join(sibling, "secret.txt")
	if err := os.WriteFile(siblingFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	guard, err := fsguard.NewWorkspaceGuard(root)
	if err != nil {
		t.Fatalf("NewWorkspaceGuard failed: %v", err)
	}

	malformed := []string{
		"",
		"sub\x00file",
		"sub\nfile",
		"sub\tfile",
	}
	for _, p := range malformed {
		if _, err := guard.Resolve(p, fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("Resolve(%q) = %v, want ErrValidation", p, err)
		}
	}

	escapes := []string{
		"../ws-evil/secret.txt",
		"sub/../../ws-evil/secret.txt",
		"nonexistent/../sub",
		siblingFile,
		`\\server\share\sketch`,
		`//server/share/sketch`,
		`\/server\share\sketch`,
		`/\server\share\sketch`,
		`\\?\C:\Windows\System32`,
		`\\.\COM5`,
		`\/.\COM5`,
		`/\.\COM5`,
		`\??\C:\Windows\System32`,
		`/??/C:/Windows/System32`,
		`\??`,
		`/??`,
		// Absolute-path '..' traversal escape-and-reenter and existence oracle checks (QA-2).
		root + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "ws-evil" + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "ws" + string(os.PathSeparator) + "sub",
		root + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "ws" + string(os.PathSeparator) + "sub",
		root + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "ws-evil" + string(os.PathSeparator) + "secret.txt" + string(os.PathSeparator) + "x",
		siblingFile + string(os.PathSeparator) + "x",
	}
	for _, p := range escapes {
		if _, err := guard.Resolve(p, fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			t.Errorf("Resolve(%q) = %v, want ErrWorkspaceEscape", p, err)
		}
	}

	// Constructor must also reject mixed-slash UNC and NT \??\ paths with ErrValidation (QA-1).
	for _, badRoot := range []string{`\/server\share`, `/\server\share`, `\??\C:\Windows`, `/??/C:/Windows`} {
		if _, err := fsguard.NewWorkspaceGuard(badRoot); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("NewWorkspaceGuard(%q) = %v, want ErrValidation", badRoot, err)
		}
		if _, err := fsguard.NewReadOnlyRootGuard(badRoot); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("NewReadOnlyRootGuard(%q) = %v, want ErrValidation", badRoot, err)
		}
	}

	if _, err := guard.Rel(siblingFile); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Errorf("Rel(siblingFile) = %v, want ErrWorkspaceEscape", err)
	}

	if runtime.GOOS == "windows" {
		// Case-insensitive match inside workspace must succeed.
		upperSub := strings.ToUpper(filepath.Join(guard.Root(), "sub"))
		if _, err := guard.Resolve(upperSub, fsguard.ResolveOpts{MustExist: true, MustBeDir: true}); err != nil {
			t.Errorf("Windows case-insensitive resolve failed for %q: %v", upperSub, err)
		}
		// Mixed-slash device and NT prefixes targeting an existing path inside root must still be rejected (QA-1).
		for _, devTarget := range []string{
			`\/.\` + filepath.Join(guard.Root(), "sub"),
			`\??\` + filepath.Join(guard.Root(), "sub"),
			`/??/` + filepath.ToSlash(filepath.Join(guard.Root(), "sub")),
		} {
			if _, err := guard.Resolve(devTarget, fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
				t.Errorf("Resolve(%q) = %v, want ErrWorkspaceEscape", devTarget, err)
			}
		}
		// Drive-relative path and Windows ADS streams must be rejected with ErrValidation.
		for _, badWin := range []string{
			"C:foo",
			"foo:bar",
			filepath.Join(guard.Root(), "blink.ino:Zone.Identifier"),
		} {
			if _, err := guard.Resolve(badWin, fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrValidation) {
				t.Errorf("Resolve(%q) = %v, want ErrValidation", badWin, err)
			}
		}
		// Different drive must fail as workspace escape.
		otherVol := `Z:\outside\file.txt`
		if strings.EqualFold(filepath.VolumeName(guard.Root()), "Z:") {
			otherVol = `Y:\outside\file.txt`
		}
		if _, err := guard.Resolve(otherVol, fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			t.Errorf("Resolve(%q) = %v, want ErrWorkspaceEscape", otherVol, err)
		}
	}
}

func TestWorkspaceGuard_SymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	outsideSecret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	insideReal := filepath.Join(root, "real")
	if err := os.MkdirAll(insideReal, 0o755); err != nil {
		t.Fatal(err)
	}

	guard, err := fsguard.NewWorkspaceGuard(root)
	if err != nil {
		t.Fatalf("NewWorkspaceGuard failed: %v", err)
	}

	// Test symlink escape (best-effort on Windows if Developer Mode is off; Windows junction test covers NTFS reparse points unconditionally).
	linkOut := filepath.Join(root, "link-out")
	if err := os.Symlink(outside, linkOut); err != nil {
		t.Skipf("os.Symlink unavailable in current environment: %v", err)
	}

	if _, err := guard.Resolve("link-out/secret.txt", fsguard.ResolveOpts{MustExist: true}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(link-out/secret.txt) = %v, want ErrWorkspaceEscape", err)
	}
	if _, err := guard.Resolve("link-out/nonexistent/out.elf", fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(link-out/nonexistent/out.elf) = %v, want ErrWorkspaceEscape", err)
	}

	// Dangling symlink pointing outside must also be rejected.
	danglingOut := filepath.Join(root, "dangling-out")
	if err := os.Symlink(filepath.Join(outside, "does-not-exist"), danglingOut); err == nil {
		if _, err := guard.Resolve("dangling-out", fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
			t.Fatalf("Resolve(dangling-out) = %v, want ErrWorkspaceEscape", err)
		}
	}

	// Symlink staying strictly inside workspace must succeed.
	linkIn := filepath.Join(root, "link-in")
	if err := os.Symlink(insideReal, linkIn); err == nil {
		got, err := guard.Resolve("link-in", fsguard.ResolveOpts{MustExist: true, MustBeDir: true})
		if err != nil {
			t.Fatalf("Resolve(link-in) unexpected error: %v", err)
		}
		if filepath.Base(got) != "real" {
			t.Fatalf("expected canonical target 'real', got %q", got)
		}
	}
}

func TestDefaultBuildPathAndExtraBuildRoots(t *testing.T) {
	root := t.TempDir()
	sketchDir := filepath.Join(root, "projects", "sensor")
	if err := os.MkdirAll(sketchDir, 0o755); err != nil {
		t.Fatal(err)
	}

	guard, err := fsguard.NewWorkspaceGuard(root)
	if err != nil {
		t.Fatalf("NewWorkspaceGuard failed: %v", err)
	}

	buildPath, err := fsguard.DefaultBuildPath(guard, sketchDir)
	if err != nil {
		t.Fatalf("DefaultBuildPath failed: %v", err)
	}

	sum := sha256.Sum256([]byte("projects/sensor"))
	wantHash := hex.EncodeToString(sum[:])[:16]
	wantSuffix := filepath.Join(".arduino-mcp", "build", wantHash)
	if !strings.HasSuffix(buildPath, wantSuffix) {
		t.Fatalf("DefaultBuildPath = %q, want suffix %q", buildPath, wantSuffix)
	}

	outside := t.TempDir()
	if _, err := fsguard.DefaultBuildPath(guard, outside); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("DefaultBuildPath(outside) = %v, want ErrWorkspaceEscape", err)
	}

	extra1 := t.TempDir()
	extra2 := t.TempDir()
	sep := string(os.PathListSeparator)
	envVal := sep + extra1 + sep + "   " + sep + extra2 + sep + extra1
	roots, err := fsguard.ParseExtraBuildRoots(envVal)
	if err != nil {
		t.Fatalf("ParseExtraBuildRoots failed: %v", err)
	}
	if len(roots) != 2 {
		t.Fatalf("expected 2 deduplicated extra roots, got %d", len(roots))
	}
	if _, err := roots[0].Resolve("out.elf", fsguard.ResolveOpts{}); err != nil {
		t.Fatalf("ReadOnlyRootGuard.Resolve failed: %v", err)
	}
	if _, err := roots[0].Resolve("../escape.elf", fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("ReadOnlyRootGuard escape check = %v, want ErrWorkspaceEscape", err)
	}

	if _, err := fsguard.ParseExtraBuildRoots(filepath.Join(extra1, "missing-dir")); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ParseExtraBuildRoots(missing) = %v, want ErrValidation", err)
	}
}

func TestWorkspaceGuard_ImplementsWorkspaceResolver(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sketch")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	guard, err := fsguard.NewWorkspaceGuard(root)
	if err != nil {
		t.Fatalf("NewWorkspaceGuard failed: %v", err)
	}

	var resolver fsguard.WorkspaceResolver = guard
	roots := resolver.Roots()
	if len(roots) != 1 || roots[0] != guard.Root() {
		t.Fatalf("Roots() = %v, want [%q]", roots, guard.Root())
	}
	// Mutating returned slice must not mutate guard state.
	roots[0] = "mutated"
	if resolver.Roots()[0] != guard.Root() {
		t.Fatalf("Roots() did not return a fresh slice copy")
	}
	if resolver.Source() != "" {
		t.Fatalf("Source() = %q, want empty", resolver.Source())
	}
	if !resolver.IsPinned() {
		t.Fatalf("IsPinned() = false, want true")
	}
	owner, err := resolver.OwningGuard(sub)
	if err != nil || owner != guard {
		t.Fatalf("OwningGuard(sub) = (%v, %v), want (%v, nil)", owner, err, guard)
	}
	ownerRoot, err := resolver.OwningGuard(guard.Root())
	if err != nil || ownerRoot != guard {
		t.Fatalf("OwningGuard(root) = (%v, %v), want (%v, nil)", ownerRoot, err, guard)
	}
	outside := t.TempDir()
	if _, err := resolver.OwningGuard(outside); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("OwningGuard(outside) = %v, want ErrWorkspaceEscape", err)
	}
}
