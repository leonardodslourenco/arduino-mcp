package crash

import (
	"bytes"
	"strings"
	"testing"
)

const benchXtensaCrash = `ESP-ROM:esp32s3-20210327
Guru Meditation Error: Core  1 panic'ed (LoadProhibited). Exception was unhandled.

Core  1 register dump:
PC      : 0x42001a24  PS      : 0x00060a30  A0      : 0x82001b10  A1      : 0x3fcebb60
A2      : 0x00000000  A3      : 0x3fc91234  A4      : 0x00000001  A5      : 0x3fcebb80
A6      : 0x00000000  A7      : 0x00000000  A8      : 0x82001a20  A9      : 0x3fcebb40
A10     : 0x00000000  A11     : 0x3fc91240  A12     : 0x00000004  A13     : 0x00000000
A14     : 0x00000000  A15     : 0x00000000  SAR     : 0x00000010  EXCCAUSE: 0x0000001c
EXCVADDR: 0x00000000  LBEG    : 0x400556d5  LEND    : 0x400556e5  LCOUNT  : 0xffffffff

Backtrace: 0x42001a21:0x3fcebb60 0x42001b0d:0x3fcebb80 0x42002345:0x3fcebba0 0x42005678:0x3fcebbc0 0x4037c123:0x3fcebbe0

ELF file SHA256: 0123456789abcdef
Rebooting...
`

const benchRISCVCrash = `ESP-ROM:esp32c3-api1-20210207
Guru Meditation Error: Core  0 panic'ed (Load access fault). Exception was unhandled.

Core  0 register dump:
MEPC    : 0x42001234  RA      : 0x42001568  SP      : 0x3fc9ab00  GP      : 0x3fc8c000
TP      : 0x3fc8d000  MCAUSE  : 0x00000005  MTVAL   : 0x00000000

Stack memory:
3fc9ab00: 0x00000000 0x42001568 0x3fc9ab20 0x42001890 0x42002010 0x00000001 0x40380120 0xdeadbeef
3fc9ab20: 0x42002400 0x3fc9ab40 0x42002800 0x00000000 0x42003000 0x40001234 0x00000000 0x00000000
3fc9ab40: 0x42003400 0x3fc9ab60 0x42003800 0x00000000 0x42004000 0x42004400 0x00000000 0x00000000

ELF file SHA256: fedcba9876543210
`

func BenchmarkCrashParse_Noisy1MB(b *testing.B) {
	noiseLine := []byte("I (12345) telemetry: temp=23.5C hum=51.2% rssi=-58 heap=198432\r\n")
	var buf bytes.Buffer
	buf.Grow(1024*1024 + len(benchXtensaCrash))
	for buf.Len() < 1024*1024 {
		buf.Write(noiseLine)
	}
	buf.WriteString(benchXtensaCrash)
	logStr := buf.String()

	b.ReportAllocs()
	b.SetBytes(int64(len(logStr)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		parsed, err := Parse(logStr, ParseOptions{FQBN: "esp32:esp32:esp32s3"})
		if err != nil {
			b.Fatal(err)
		}
		if len(parsed.Addresses) == 0 {
			b.Fatal("expected addresses")
		}
	}
}

func BenchmarkCrashParse_XtensaBacktrace(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		parsed, err := Parse(benchXtensaCrash, ParseOptions{FQBN: "esp32:esp32:esp32s3"})
		if err != nil {
			b.Fatal(err)
		}
		if len(parsed.Addresses) == 0 {
			b.Fatal("expected addresses")
		}
	}
}

func BenchmarkCrashParse_RISCVStack(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		parsed, err := Parse(benchRISCVCrash, ParseOptions{FQBN: "esp32:esp32:esp32c3"})
		if err != nil {
			b.Fatal(err)
		}
		if len(parsed.Addresses) == 0 {
			b.Fatal("expected addresses")
		}
	}
}

func BenchmarkParseAddr2LineOutput(b *testing.B) {
	var sb strings.Builder
	for i := 0; i < 32; i++ {
		sb.WriteString("0x42001a24: readSensor() at C:\\workspace\\sketch\\sketch.ino:42 (discriminator 1)\r\n")
		sb.WriteString(" (inlined by) loop() at C:\\workspace\\sketch\\sketch.ino:99\r\n")
	}
	out := sb.String()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		frames, truncated := parseAddr2LineOutput(out)
		if truncated || len(frames) != 64 {
			b.Fatalf("expected 64 frames (truncated=%v), got %d", truncated, len(frames))
		}
	}
}

func BenchmarkCompareToolchainVersions(b *testing.B) {
	pairs := [][2]string{
		{"14.2.0_20241119", "14.2.0_20240906"},
		{"12.2.0_20230208", "13.2.0-rc1"},
		{"8.4.0-esp-2021r2-patch5", "8.4.0-esp-2021r2-patch3"},
		{"3.0.0-beta.2", "3.0.0-alpha.10"},
	}
	sink := 0
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p := pairs[i%len(pairs)]
		sink += CompareToolchainVersions(p[0], p[1])
	}
	_ = sink
}
