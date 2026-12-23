//go:build windows

package execx

import (
	"syscall"
	"testing"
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
