package fsguard_test

import (
	"strings"
	"testing"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

func TestValidateFQBN(t *testing.T) {
	// Realistic 350+ char ESP32-S3 FQBN with dotted option values (e.g. UploadSpeed, FlashFreq, versioned scheme).
	longESP32FQBN := "esp32:esp32:esp32s3:" +
		"JTAGAdapter=default,PSRAM=opi,FlashMode=qio,FlashSize=16M,LoopCore=1,EventsCore=1," +
		"USBMode=hwcdc,CDCOnBoot=cdc,MSCOnBoot=default,DFUOnBoot=default,UploadMode=default," +
		"PartitionScheme=app3M_fat9M_16MB,CPUFreq=240,UploadSpeed=921600,DebugLevel=none," +
		"EraseFlash=none,ZigbeeMode=default,CustomRev=v1.2.3," +
		"ExtraOptionA=" + strings.Repeat("a", 80) + ",ExtraOptionB=1.5.0"
	if len(longESP32FQBN) <= 350 {
		t.Fatalf("expected longESP32FQBN > 350 chars, got %d", len(longESP32FQBN))
	}

	valid := []string{
		"arduino:avr:uno",
		"esp32:esp32:esp32",
		"esp32:esp32:esp32s3:CDCOnBoot=cdc,FlashSize=16M,PartitionScheme=huge_app",
		"esp8266:esp8266:nodemcuv2:xtal=80,vt=flash,exception=disabled",
		"vendor_1:arch-2:board_3:opt-1=val_1",
		"esp32:esp32:esp32s3:CustomOpt=v1.2.3,Baud=115200",
		longESP32FQBN,
	}
	for _, fqbn := range valid {
		if err := fsguard.ValidateFQBN(fqbn); err != nil {
			t.Errorf("ValidateFQBN(%q) unexpected error: %v", fqbn, err)
		}
	}

	invalid := []string{
		"",
		"-esp32:esp32:esp32",
		"esp32:esp32",
		"esp32:esp32:",
		":esp32:esp32",
		"esp32:esp32:esp32:",
		"esp32:esp32:esp32:opt1,",
		"esp32:esp32:esp32:,opt1",
		"esp32:esp32:esp32:opt1",
		"esp32:esp32:esp32:opt1=",
		"esp32:esp32:esp32:=val1",
		"esp32:esp32:esp32:-opt1=val1",
		"esp32:esp32:esp32:_opt1=val1",
		"esp32:esp32:esp32:opt1=a=b",
		"esp32:esp32:esp32:opt1=.",
		"esp32:esp32:esp32:opt1=..",
		"esp32:esp32:esp32:opt1=a..b",
		"esp32:esp32:esp32:opt.1=val",
		"esp32:esp32:esp32;calc",
		"esp32:esp32:esp32 && whoami",
		"esp32:esp32:esp32\n",
		"esp32:esp32: esp32",
		"esp32:esp32:esp32\x00",
		"esp32:esp32:esp32:opt=" + strings.Repeat("a", 1025),
		"esp32:esp32:..bad",
		"esp32:..arch:board",
	}
	for _, fqbn := range invalid {
		err := fsguard.ValidateFQBN(fqbn)
		if err == nil {
			t.Errorf("ValidateFQBN(%q) expected error, got nil", fqbn)
			continue
		}
		if !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("ValidateFQBN(%q) expected ErrValidation, got %v", fqbn, err)
		}
	}
}

func TestValidateAndNormalizePortForOS(t *testing.T) {
	winValid := []struct {
		in   string
		want string
	}{
		{"COM1", "COM1"},
		{"com5", "COM5"},
		{"COM12", "COM12"},
		{"COM999", "COM999"},
		{`\\.\COM10`, "COM10"},
		{`\\.\com3`, "COM3"},
	}
	for _, tc := range winValid {
		if err := fsguard.ValidatePortForOS(tc.in, "windows"); err != nil {
			t.Errorf("ValidatePortForOS(%q, windows) unexpected error: %v", tc.in, err)
		}
		got, err := fsguard.NormalizePortKeyForOS(tc.in, "windows")
		if err != nil {
			t.Errorf("NormalizePortKeyForOS(%q, windows) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("NormalizePortKeyForOS(%q, windows) = %q, want %q", tc.in, got, tc.want)
		}
	}

	winInvalid := []string{
		"",
		"COM0",
		"COM1000",
		"COM",
		"LPT1",
		"/dev/ttyUSB0",
		`\\?\COM5`,
		"COM5;calc",
		" COM5",
		"COM5\x00",
	}
	for _, port := range winInvalid {
		if err := fsguard.ValidatePortForOS(port, "windows"); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("ValidatePortForOS(%q, windows) = %v, want ErrValidation", port, err)
		}
		if _, err := fsguard.NormalizePortKeyForOS(port, "windows"); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("NormalizePortKeyForOS(%q, windows) = %v, want ErrValidation", port, err)
		}
	}

	unixValid := []struct {
		in   string
		want string
	}{
		{"/dev/ttyUSB0", "/dev/ttyUSB0"},
		{"/dev/ttyACM1", "/dev/ttyACM1"},
		{"/dev/ttyAMA0", "/dev/ttyAMA0"},
		{"/dev/ttyS0", "/dev/ttyS0"},
		{"/dev/tty.usbserial-0001", "/dev/tty.usbserial-0001"},
		{"/dev/cu.SLAB_USBtoUART", "/dev/cu.SLAB_USBtoUART"},
		{"/dev/cu.usbmodem14201", "/dev/cu.usbmodem14201"},
		{"/dev/serial/by-id/usb-Espressif_USB_JTAG_serial_debug_unit_AA:BB:CC:DD:EE:FF-if00", "/dev/serial/by-id/usb-Espressif_USB_JTAG_serial_debug_unit_AA:BB:CC:DD:EE:FF-if00"},
		{"/dev/serial/by-path/pci-0000:00:14.0-usb-0:1.2:1.0-port0", "/dev/serial/by-path/pci-0000:00:14.0-usb-0:1.2:1.0-port0"},
		{"/dev/serial/by-id/usb-FTDI_FT232R+USB_UART-if00-port0", "/dev/serial/by-id/usb-FTDI_FT232R+USB_UART-if00-port0"},
		{"/dev/tty." + strings.Repeat("a", 200), "/dev/tty." + strings.Repeat("a", 200)},
	}
	for _, tc := range unixValid {
		if err := fsguard.ValidatePortForOS(tc.in, "linux"); err != nil {
			t.Errorf("ValidatePortForOS(%q, linux) unexpected error: %v", tc.in, err)
		}
		got, err := fsguard.NormalizePortKeyForOS(tc.in, "linux")
		if err != nil {
			t.Errorf("NormalizePortKeyForOS(%q, linux) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("NormalizePortKeyForOS(%q, linux) = %q, want %q", tc.in, got, tc.want)
		}
	}

	unixInvalid := []string{
		"",
		"COM5",
		"/dev/sda1",
		"/dev/ttyUSB",
		"/dev/ttyUSB0/../ttyUSB1",
		"/tmp/ttyUSB0",
		"/dev/ttyUSB0;ls",
		"/dev/cu.foo/bar",
		"/dev/ttyUSB0\n",
		"/dev/tty." + strings.Repeat("a", 250),
		"/dev/serial/by-id/",
		"/dev/serial/by-id/.hidden",
		"/dev/serial/by-id/-leading-dash",
		"/dev/serial/by-id/foo/../bar",
		"/dev/serial/by-id/foo/bar",
		"/dev/serial/by-path/",
		"/dev/serial/by-path/foo..bar",
		"/dev/serial/by-path/foo bar",
		"/dev/serial/by-uuid/abc",
	}
	for _, port := range unixInvalid {
		if err := fsguard.ValidatePortForOS(port, "linux"); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("ValidatePortForOS(%q, linux) = %v, want ErrValidation", port, err)
		}
	}
}

func TestValidateHexAddr(t *testing.T) {
	valid := []string{
		"0x400d1234",
		"0x400DABCD",
		"0x00000000",
		"0xffffffff",
	}
	for _, addr := range valid {
		if err := fsguard.ValidateHexAddr(addr); err != nil {
			t.Errorf("ValidateHexAddr(%q) unexpected error: %v", addr, err)
		}
	}

	invalid := []string{
		"",
		"400d1234",
		"0X400d1234",
		"0x400d123",
		"0x400d12345",
		"0x400d123g",
		"-0x400d1234",
		"0x400d1234;id",
		"0x400d1234\n",
	}
	for _, addr := range invalid {
		if err := fsguard.ValidateHexAddr(addr); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("ValidateHexAddr(%q) = %v, want ErrValidation", addr, err)
		}
	}
}
