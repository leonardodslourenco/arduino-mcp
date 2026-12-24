//go:build windows

package fsguard_test

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unicode/utf16"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

func createJunction(linkPath, targetPath string) error {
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
	// PathBuffer: subst + NUL(2 bytes) + print + NUL(2 bytes)
	pathBufLen := substLen + 2 + printLen + 2
	dataLen := reparseMountPointHdrBytes + pathBufLen
	buf := make([]byte, 8+dataLen)

	binary.LittleEndian.PutUint32(buf[0:4], ioReparseTagMountPoint)
	binary.LittleEndian.PutUint16(buf[4:6], uint16(dataLen))
	binary.LittleEndian.PutUint16(buf[6:8], 0)
	// MountPointReparseBuffer header
	binary.LittleEndian.PutUint16(buf[8:10], 0)
	binary.LittleEndian.PutUint16(buf[10:12], uint16(substLen))
	binary.LittleEndian.PutUint16(buf[12:14], uint16(substLen+2))
	binary.LittleEndian.PutUint16(buf[14:16], uint16(printLen))

	off := 16
	for _, u := range substUTF16 {
		binary.LittleEndian.PutUint16(buf[off:off+2], u)
		off += 2
	}
	off += 2 // NUL terminator
	for _, u := range printUTF16 {
		binary.LittleEndian.PutUint16(buf[off:off+2], u)
		off += 2
	}

	var returned uint32
	if err := syscall.DeviceIoControl(
		h,
		fsctlSetReparsePoint,
		&buf[0],
		uint32(len(buf)),
		nil,
		0,
		&returned,
		nil,
	); err != nil {
		_ = os.Remove(linkPath)
		return err
	}
	return nil
}

func TestWorkspaceGuard_WindowsJunctionEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.elf"), []byte("\x7fELF"), 0o644); err != nil {
		t.Fatal(err)
	}
	insideReal := filepath.Join(root, "real-dir")
	if err := os.MkdirAll(insideReal, 0o755); err != nil {
		t.Fatal(err)
	}

	guard, err := fsguard.NewWorkspaceGuard(root)
	if err != nil {
		t.Fatalf("NewWorkspaceGuard failed: %v", err)
	}

	juncOut := filepath.Join(root, "junc-out")
	if err := createJunction(juncOut, outside); err != nil {
		t.Fatalf("createJunction failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(juncOut) })

	if _, err := guard.Resolve("junc-out/secret.elf", fsguard.ResolveOpts{MustExist: true}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(junc-out/secret.elf) = %v, want ErrWorkspaceEscape", err)
	}
	if _, err := guard.Resolve("junc-out/newdir/out.elf", fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(junc-out/newdir/out.elf) = %v, want ErrWorkspaceEscape", err)
	}

	// Dangling junction (target removed after creation) must also be rejected.
	danglingTarget := filepath.Join(outside, "will-delete")
	if err := os.MkdirAll(danglingTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	juncDangling := filepath.Join(root, "junc-dangling")
	if err := createJunction(juncDangling, danglingTarget); err != nil {
		t.Fatalf("createJunction dangling failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(juncDangling) })
	if err := os.Remove(danglingTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.Resolve("junc-dangling/new.elf", fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(junc-dangling/new.elf) = %v, want ErrWorkspaceEscape", err)
	}

	// In-workspace junction must resolve safely to canonical target inside workspace.
	juncIn := filepath.Join(root, "junc-in")
	if err := createJunction(juncIn, insideReal); err != nil {
		t.Fatalf("createJunction inside failed: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(juncIn) })
	got, err := guard.Resolve("junc-in", fsguard.ResolveOpts{MustExist: true, MustBeDir: true})
	if err != nil {
		t.Fatalf("Resolve(junc-in) unexpected error: %v", err)
	}
	if filepath.Base(got) != "real-dir" {
		t.Fatalf("expected canonical target 'real-dir', got %q", got)
	}
}

func TestWorkspaceGuard_WindowsReservedNamesTrailingDotsAndOutsideDangling(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	guard, err := fsguard.NewWorkspaceGuard(root)
	if err != nil {
		t.Fatal(err)
	}

	validationBad := []string{
		"NUL",
		"CON.ino",
		"sub/COM1",
		"sub/COM1.txt",
		"sub/lpt9.h",
		"sub/aux",
		"sub/prn ",
		"trailing.",
		"trailing ",
		"sub/bad./file.ino",
		"sub/bad /file.ino",
	}
	for _, p := range validationBad {
		if _, err := guard.Resolve(p, fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("Resolve(%q) = %v, want ErrValidation", p, err)
		}
	}

	// Traversal '..' must still return ErrWorkspaceEscape (not ErrValidation).
	if _, err := guard.Resolve("../escape", fsguard.ResolveOpts{}); !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Errorf("Resolve(../escape) = %v, want ErrWorkspaceEscape", err)
	}

	// Dangling junction outside workspace must return generic ErrWorkspaceEscape without dangling-link details.
	missingTarget := filepath.Join(outside, "gone")
	if err := os.MkdirAll(missingTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideJunc := filepath.Join(outside, "link-out")
	if err := createJunction(outsideJunc, missingTarget); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(outsideJunc) })
	if err := os.Remove(missingTarget); err != nil {
		t.Fatal(err)
	}
	_, err = guard.Resolve(filepath.Join(outsideJunc, "file.ino"), fsguard.ResolveOpts{})
	if !domain.IsCode(err, domain.ErrWorkspaceEscape) {
		t.Fatalf("Resolve(outside dangling junction) = %v, want ErrWorkspaceEscape", err)
	}
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "dangling") {
		t.Fatalf("outside dangling junction leaked link oracle: %v", err)
	}
}
