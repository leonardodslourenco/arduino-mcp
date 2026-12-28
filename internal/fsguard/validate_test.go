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

func TestValidateCoreSpec(t *testing.T) {
	valid := []string{
		"arduino:avr",
		"esp32:esp32",
		"esp8266:esp8266@3.1.2",
		"esp32:esp32@3.2.0-rc1+build.1",
		"vendor.1:arch_2@1.0.0",
		"MyVendor:my-arch@2.3.4",
	}
	for _, spec := range valid {
		if err := fsguard.ValidateCoreSpec(spec); err != nil {
			t.Errorf("ValidateCoreSpec(%q) unexpected error: %v", spec, err)
		}
	}

	invalid := []string{
		"",
		"arduino",
		"arduino:",
		":avr",
		"arduino:avr:uno",
		"arduino:avr@",
		"arduino:avr@1.0@2.0",
		"-arduino:avr",
		"arduino:-avr",
		"arduino:avr@-1.0",
		"arduino:avr:uno",
		"arduino:avr with space",
		"arduino:avr\n",
		"arduino:avr\t",
		"arduino:avr\x00",
		"arduino:avr\x7f",
		"arduino:..avr",
		"..:avr",
		"arduino:avr@1..2",
		"https://example.com/pkg.json",
		"arduino/avr:core",
		`arduino\avr:core`,
		"arduino:avr/" + strings.Repeat("a", 10),
		"a:b@" + strings.Repeat("1", 130),
		strings.Repeat("a", 65) + ":" + strings.Repeat("b", 65),
		"arduino:avr@1.0;id",
		"arduino:avr@1.0 beta",
		".arduino:avr",
		"arduino:.avr",
		"arduino:avr@.1",
	}
	for _, spec := range invalid {
		err := fsguard.ValidateCoreSpec(spec)
		if !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("ValidateCoreSpec(%q) = %v, want ErrValidation", spec, err)
		}
	}
}

func TestValidateLibrarySpec(t *testing.T) {
	valid := []string{
		"ArduinoJson",
		"ArduinoJson@7.3.1",
		"Adafruit GFX Library",
		"Adafruit GFX Library@1.11.11",
		"FastLED@3.9.0-beta.1+meta",
		"WiFiManager@2.0.17",
		"PubSubClient",
		"U8g2",
		"ESP32-BLE-Arduino@1.0.1",
	}
	for _, spec := range valid {
		if err := fsguard.ValidateLibrarySpec(spec); err != nil {
			t.Errorf("ValidateLibrarySpec(%q) unexpected error: %v", spec, err)
		}
	}

	invalid := []string{
		"",
		" ",
		" ArduinoJson",
		"ArduinoJson ",
		"Adafruit\tGFX",
		"ArduinoJson\n",
		"ArduinoJson\r\n",
		"ArduinoJson\x00",
		"ArduinoJson\x7f",
		"-ArduinoJson",
		"--zip-path",
		"ArduinoJson@",
		"@1.0.0",
		"ArduinoJson@1.0@2.0",
		"ArduinoJson@-1.0",
		"ArduinoJson@1..2",
		"ArduinoJson@1.0 beta",
		"https://github.com/bblanchon/ArduinoJson.git",
		"http://example.com/lib.zip",
		"file:///tmp/lib.zip",
		"git@github.com:org/repo.git",
		"GIT@github.com:org/repo",
		"foo/bar",
		`foo\bar`,
		"foo..bar",
		"../secret",
		"MyLib.zip",
		"MyLib.ZIP",
		"MyLib.git",
		"MyLib.tar",
		"MyLib.tar.gz",
		"MyLib.tgz",
		"MyLib.tar.bz2",
		"MyLib.tar.xz",
		"MyLib.zip@1.0.0",
		"MyLib.tar.gz@2.0.0",
		"MyLib;whoami",
		"MyLib|cat",
		"MyLib&echo",
		"MyLib$HOME",
		"MyLib`id`",
		"MyLib<in",
		"MyLib>out",
		"MyLib(a)",
		"MyLib{a}",
		`MyLib"quoted"`,
		"MyLib'quoted'",
		"MyLib @1.0.0",
		"MyLib@ 1.0.0",
		strings.Repeat("L", 129),
		"Adafruit  GFX",
	}
	for _, spec := range invalid {
		err := fsguard.ValidateLibrarySpec(spec)
		if !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("ValidateLibrarySpec(%q) = %v, want ErrValidation", spec, err)
		}
	}
}

func TestParseAndValidateSearchQuery(t *testing.T) {
	valid := []struct {
		in   string
		want []string
	}{
		{"WiFi", []string{"WiFi"}},
		{"  Adafruit   GFX   Library  ", []string{"Adafruit", "GFX", "Library"}},
		{"BME280 i2c", []string{"BME280", "i2c"}},
		{"ab", []string{"ab"}},
		{strings.Repeat("a", 128), []string{strings.Repeat("a", 128)}},
	}
	for _, tc := range valid {
		got, err := fsguard.ParseSearchQuery(tc.in)
		if err != nil {
			t.Errorf("ParseSearchQuery(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("ParseSearchQuery(%q) = %v, want %v", tc.in, got, tc.want)
		}
		if err := fsguard.ValidateSearchQuery(tc.in); err != nil {
			t.Errorf("ValidateSearchQuery(%q) unexpected error: %v", tc.in, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		"a",
		" a ",
		"-flag",
		"--all",
		"adafruit --zip-path",
		"adafruit -b",
		"wifi\tscan",
		"wifi\nscan",
		"wifi\rscan",
		"wifi\x00",
		"wifi\x7f",
		strings.Repeat("a", 129),
	}
	for _, q := range invalid {
		if _, err := fsguard.ParseSearchQuery(q); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("ParseSearchQuery(%q) = %v, want ErrValidation", q, err)
		}
		if err := fsguard.ValidateSearchQuery(q); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("ValidateSearchQuery(%q) = %v, want ErrValidation", q, err)
		}
	}
}
