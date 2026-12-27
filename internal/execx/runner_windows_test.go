//go:build windows

package execx

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

func TestCreateKillOnCloseJob_Succeeds(t *testing.T) {
	handle, err := createKillOnCloseJob()
	if err != nil {
		t.Fatalf("createKillOnCloseJob failed: %v", err)
	}
	if handle == 0 {
		t.Fatalf("expected non-zero Job Object handle")
	}
	if err := syscall.CloseHandle(handle); err != nil {
		t.Fatalf("CloseHandle failed: %v", err)
	}
}

func TestValidateBinaryTarget_RejectsScriptsAndPATHShadowing(t *testing.T) {
	runner := NewOSRunner(nil)

	direct := []string{
		`C:\tools\shim.bat`,
		`C:\tools\shim.CMD`,
		`C:\tools\run.ps1`,
		`C:\tools\run.vbs`,
		`C:\tools\run.vbe`,
		`C:\tools\run.js`,
		`C:\tools\run.jse`,
		`C:\tools\run.wsf`,
		`C:\tools\run.wsh`,
		`C:\tools\run.hta`,
		`C:\tools\run.scr`,
	}
	for _, bin := range direct {
		if _, err := runner.Run(context.Background(), CommandSpec{Binary: bin}); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("Run(%q) err = %v, want VALIDATION_ERROR", bin, err)
		}
	}

	dir := t.TempDir()
	batPath := filepath.Join(dir, "fake-arduino-cli.bat")
	if err := os.WriteFile(batPath, []byte("@echo off\r\necho shadowed\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if _, err := runner.Run(context.Background(), CommandSpec{Binary: "fake-arduino-cli"}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("PATH-shadowed .bat error = %v, want VALIDATION_ERROR", err)
	}

	// Extensionless path WITH separators must still resolve via LookPath/PATHEXT and reject .bat shims (AUD-B1).
	shimPath := filepath.Join(dir, "shim.bat")
	if err := os.WriteFile(shimPath, []byte("@echo off\r\necho pwned\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extlessBackslash := filepath.Join(dir, "shim")
	extlessSlash := filepath.ToSlash(extlessBackslash)
	for _, bin := range []string{extlessBackslash, extlessSlash} {
		if _, err := runner.Run(context.Background(), CommandSpec{Binary: bin}); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("extensionless path with separator Run(%q) err = %v, want VALIDATION_ERROR", bin, err)
		}
	}
	t.Chdir(dir)
	if _, err := runner.Run(context.Background(), CommandSpec{Binary: `.\shim`}); !domain.IsCode(err, domain.ErrValidation) {
		t.Errorf("relative extensionless path Run(`.\\shim`) err = %v, want VALIDATION_ERROR", err)
	}
	if err := ValidateBinarySafety(batPath); !domain.IsCode(err, domain.ErrValidation) {
		t.Errorf("ValidateBinarySafety(%q) err = %v, want VALIDATION_ERROR", batPath, err)
	}
}
