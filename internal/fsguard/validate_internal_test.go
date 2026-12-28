package fsguard

import (
	"errors"
	"os"
	"testing"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

func TestNormalizePortKeyForOS_LinuxSymlinkCanonicalization(t *testing.T) {
	orig := evalSymlinks
	t.Cleanup(func() { evalSymlinks = orig })

	const byID = "/dev/serial/by-id/usb-Espressif_USB_JTAG-if00"
	const byPath = "/dev/serial/by-path/pci-0000:00:14.0-usb-0:1:1.0"

	t.Run("valid symlink resolves to canonical target", func(t *testing.T) {
		evalSymlinks = func(p string) (string, error) {
			if p == byID {
				return "/dev/ttyACM0", nil
			}
			if p == byPath {
				return "/dev/ttyUSB1", nil
			}
			return "", os.ErrNotExist
		}
		got, err := NormalizePortKeyForOS(byID, "linux")
		if err != nil || got != "/dev/ttyACM0" {
			t.Fatalf("NormalizePortKeyForOS(%q) = (%q, %v), want (/dev/ttyACM0, nil)", byID, got, err)
		}
		got, err = NormalizePortKeyForOS(byPath, "linux")
		if err != nil || got != "/dev/ttyUSB1" {
			t.Fatalf("NormalizePortKeyForOS(%q) = (%q, %v), want (/dev/ttyUSB1, nil)", byPath, got, err)
		}
	})

	t.Run("hijacked symlink target rejected with ErrValidation", func(t *testing.T) {
		evalSymlinks = func(string) (string, error) {
			return "/dev/sda1", nil
		}
		_, err := NormalizePortKeyForOS(byID, "linux")
		if !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("hijacked target err = %v, want ErrValidation", err)
		}
	})

	t.Run("disconnected device ErrNotExist falls back to cleaned path", func(t *testing.T) {
		evalSymlinks = func(string) (string, error) {
			return "", os.ErrNotExist
		}
		got, err := NormalizePortKeyForOS(byID, "linux")
		if err != nil || got != byID {
			t.Fatalf("ErrNotExist fallback = (%q, %v), want (%q, nil)", got, err, byID)
		}
	})

	t.Run("non-ErrNotExist symlink error rejected with ErrValidation", func(t *testing.T) {
		evalSymlinks = func(string) (string, error) {
			return "", errors.New("permission denied")
		}
		_, err := NormalizePortKeyForOS(byID, "linux")
		if !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("other symlink error = %v, want ErrValidation", err)
		}
	})

	t.Run("non-linux does not invoke evalSymlinks", func(t *testing.T) {
		evalSymlinks = func(string) (string, error) {
			t.Fatal("evalSymlinks must not be called on darwin")
			return "", nil
		}
		got, err := NormalizePortKeyForOS(byID, "darwin")
		if err != nil || got != byID {
			t.Fatalf("darwin result = (%q, %v), want (%q, nil)", got, err, byID)
		}
	})
}
