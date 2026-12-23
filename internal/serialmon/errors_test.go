package serialmon

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"go.bug.st/serial"
)

func TestClassifyPortError_SerialPortErrors(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantCode domain.ErrorCode
	}{
		{
			name:     "port busy",
			err:      &serial.PortError{},
			wantCode: domain.ErrPortAccessDenied,
		},
		{
			name:     "nil error",
			err:      nil,
			wantCode: "",
		},
	}
	// Note: serial.PortError has unexported code field, so verify real behavior
	// via errno / wrapped text plus ensure zero-value PortError (PortBusy = 0) maps properly.
	for _, tc := range tests {
		got := ClassifyPortError("COM5", tc.err)
		if tc.wantCode == "" {
			if got != nil {
				t.Fatalf("%s: expected nil, got %v", tc.name, got)
			}
			continue
		}
		if !domain.IsCode(got, tc.wantCode) {
			t.Fatalf("%s: expected code %s, got %v", tc.name, tc.wantCode, got)
		}
	}
}

func TestClassifyPortError_ErrnoValues(t *testing.T) {
	type errnoCase struct {
		name     string
		err      error
		wantCode domain.ErrorCode
	}
	var tests []errnoCase
	if runtime.GOOS == "windows" {
		tests = []errnoCase{
			{
				name:     "windows access denied (5)",
				err:      syscall.Errno(5),
				wantCode: domain.ErrPortAccessDenied,
			},
			{
				name:     "windows sharing violation (32)",
				err:      syscall.Errno(32),
				wantCode: domain.ErrPortAccessDenied,
			},
			{
				name:     "windows busy (170)",
				err:      syscall.Errno(170),
				wantCode: domain.ErrPortAccessDenied,
			},
			{
				name:     "wrapped windows errno 5",
				err:      fmt.Errorf("open COM5: %w", syscall.Errno(5)),
				wantCode: domain.ErrPortAccessDenied,
			},
			{
				name:     "windows file not found (2)",
				err:      syscall.Errno(2),
				wantCode: domain.ErrPortNotFound,
			},
		}
	} else {
		tests = []errnoCase{
			{
				name:     "unix eacces",
				err:      syscall.EACCES,
				wantCode: domain.ErrPortAccessDenied,
			},
			{
				name:     "unix eperm",
				err:      syscall.EPERM,
				wantCode: domain.ErrPortAccessDenied,
			},
			{
				name:     "unix ebusy",
				err:      syscall.EBUSY,
				wantCode: domain.ErrPortAccessDenied,
			},
			{
				name:     "unix enoent",
				err:      syscall.ENOENT,
				wantCode: domain.ErrPortNotFound,
			},
		}
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyPortError("COM5", tc.err)
			if !domain.IsCode(got, tc.wantCode) {
				t.Fatalf("expected code %s, got %v", tc.wantCode, got)
			}
			if !errors.Is(got, tc.err) {
				t.Fatalf("expected error chain to preserve cause %v, got %v", tc.err, got)
			}
		})
	}
}

func TestClassifyPortLockText(t *testing.T) {
	lockCases := []struct {
		name string
		text string
	}{
		{"esptool winerror 5", "serial.serialutil.SerialException: could not open port 'COM5': PermissionError(13, 'Access is denied.', None, 5)"},
		{"winerror 5 tag", "WinError 5 while opening COM5"},
		{"winerror 32 tag", "OSError: [WinError 32] The process cannot access the file because it is being used by another process"},
		{"winerror 170 tag", "WinError 170: The requested resource is in use"},
		{"arduino cli busy", "Error opening serial port 'COM3': port busy"},
		{"unix permission denied", "open /dev/ttyUSB0: permission denied"},
		{"unix resource busy", "could not open port /dev/ttyACM0: [Errno 16] Device or resource busy"},
		{"eacces token", "serial open failed: EACCES"},
		{"ebusy token", "serial open failed: EBUSY"},
		{"eperm token", "serial open failed: EPERM"},
	}

	for _, tc := range lockCases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyPortLockText("COM5", tc.text)
			if !domain.IsCode(got, domain.ErrPortAccessDenied) {
				t.Fatalf("expected ErrPortAccessDenied for %q, got %v", tc.text, got)
			}
			docErr, ok := domain.AsDoctorError(got)
			if !ok {
				t.Fatalf("expected *domain.DoctorError")
			}
			hintLower := strings.ToLower(docErr.Hint)
			if !strings.Contains(hintLower, "will not automatically terminate") {
				t.Fatalf("expected non-destructive hint, got: %s", docErr.Hint)
			}
			if strings.Contains(hintLower, "taskkill") || strings.Contains(hintLower, "kill -9") {
				t.Fatalf("hint must not suggest killing processes: %s", docErr.Hint)
			}
		})
	}

	nonLockCases := []struct {
		name string
		text string
	}{
		{"empty", ""},
		{"bare could not open port", "could not open port 'COM5'"},
		{"file not found", "FileNotFoundError(2, 'The system cannot find the file specified.', None, 2)"},
		{"no such file", "could not open port '/dev/ttyUSB0': No such file or directory"},
		{"timeout", "serial write timeout"},
	}

	for _, tc := range nonLockCases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyPortLockText("COM5", tc.text)
			if got != nil {
				t.Fatalf("expected nil for non-lock text %q, got %v", tc.text, got)
			}
		})
	}
}

func TestClassifyPortError_FileNotFoundNotMisclassified(t *testing.T) {
	err := errors.New("FileNotFoundError(2, 'The system cannot find the file specified.', None, 2)")
	got := ClassifyPortError("COM99", err)
	if !domain.IsCode(got, domain.ErrPortNotFound) {
		t.Fatalf("expected ErrPortNotFound, got %v", got)
	}
}

func TestTruncateForDetail_UTF8Safe(t *testing.T) {
	s := "abcédef" // 'é' occupies bytes 3..4
	got := truncateForDetail(s, 4)
	if got != "abc..." {
		t.Fatalf("truncateForDetail(%q, 4) = %q, want %q", s, got, "abc...")
	}
}
