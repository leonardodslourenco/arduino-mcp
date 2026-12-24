package crash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

func loadCrashFixture(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "crashes", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(data)
}

func TestParse_ESP32XtensaLoadProhibited(t *testing.T) {
	raw := loadCrashFixture(t, "esp32_xtensa_load_prohibited.txt")

	parsed, err := Parse(raw, ParseOptions{})
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if parsed.Type != CrashTypeGuruMeditation {
		t.Fatalf("Type = %q, want %q", parsed.Type, CrashTypeGuruMeditation)
	}
	if parsed.Arch != domain.ArchESP32Xtensa {
		t.Fatalf("Arch = %q, want %q", parsed.Arch, domain.ArchESP32Xtensa)
	}
	if parsed.CoreID == nil || *parsed.CoreID != 0 {
		t.Fatalf("CoreID = %v, want 0", parsed.CoreID)
	}
	if parsed.ExceptionReason != "LoadProhibited" {
		t.Fatalf("ExceptionReason = %q, want %q", parsed.ExceptionReason, "LoadProhibited")
	}
	if parsed.PC != "0x400d1234" {
		t.Fatalf("PC = %q, want %q", parsed.PC, "0x400d1234")
	}
	if parsed.FaultAddr != "0x00000014" {
		t.Fatalf("FaultAddr = %q, want %q", parsed.FaultAddr, "0x00000014")
	}
	if parsed.AddressSource != AddressSourceBacktrace {
		t.Fatalf("AddressSource = %q, want %q", parsed.AddressSource, AddressSourceBacktrace)
	}
	if parsed.ParseStatus != ParseStatusComplete {
		t.Fatalf("ParseStatus = %q, want %q", parsed.ParseStatus, ParseStatusComplete)
	}
	if parsed.CorruptedBacktrace {
		t.Fatalf("CorruptedBacktrace = true, want false")
	}
	if parsed.TotalCrashBlocks != 1 {
		t.Fatalf("TotalCrashBlocks = %d, want 1", parsed.TotalCrashBlocks)
	}

	wantAddrs := []string{"0x400d1234", "0x400d155d", "0x400d2a18", "0x40089abc"}
	if !reflect.DeepEqual(parsed.Addresses, wantAddrs) {
		t.Fatalf("Addresses = %v, want %v", parsed.Addresses, wantAddrs)
	}
	if parsed.Registers["A0"] != "0x800d1560" || parsed.Registers["A15"] != "0x00000000" {
		t.Fatalf("Registers missing A0/A15: %v", parsed.Registers)
	}
	if len(parsed.RawExcerpt) == 0 || len(parsed.RawExcerpt) > MaxRawExcerptBytes {
		t.Fatalf("RawExcerpt length = %d, want 1..%d", len(parsed.RawExcerpt), MaxRawExcerptBytes)
	}

	// Verify Core 0 is never dropped by JSON omitempty.
	encoded, err := json.Marshal(parsed)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	if !strings.Contains(string(encoded), `"core_id":0`) {
		t.Fatalf("JSON output omitted core_id:0: %s", encoded)
	}
}

func TestParse_ESP32S3CorruptedBacktraceAndPartial(t *testing.T) {
	raw := loadCrashFixture(t, "esp32s3_corrupted_backtrace.txt")
	parsed, err := Parse(raw, ParseOptions{})
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if parsed.Arch != domain.ArchESP32Xtensa {
		t.Fatalf("Arch = %q, want %q", parsed.Arch, domain.ArchESP32Xtensa)
	}
	if parsed.ChipHint != "esp32s3" {
		t.Fatalf("ChipHint = %q, want %q", parsed.ChipHint, "esp32s3")
	}
	if parsed.CoreID == nil || *parsed.CoreID != 1 {
		t.Fatalf("CoreID = %v, want 1", parsed.CoreID)
	}
	if !parsed.CorruptedBacktrace {
		t.Fatalf("CorruptedBacktrace = false, want true")
	}
	if parsed.ParseStatus != ParseStatusPartial {
		t.Fatalf("ParseStatus = %q, want %q", parsed.ParseStatus, ParseStatusPartial)
	}
	wantAddrs := []string{"0x42004565", "0x4200488d", "0x42005110"}
	if !reflect.DeepEqual(parsed.Addresses, wantAddrs) {
		t.Fatalf("Addresses = %v, want %v", parsed.Addresses, wantAddrs)
	}
	if len(parsed.Warnings) == 0 {
		t.Fatalf("expected warning for corrupted backtrace")
	}

	// Partial Xtensa without Backtrace line falls back to PC register.
	partial := loadCrashFixture(t, "partial_truncated_xtensa.txt")
	p2, err := Parse(partial, ParseOptions{})
	if err != nil {
		t.Fatalf("Parse(partial) error = %v", err)
	}
	if p2.ParseStatus != ParseStatusPartial {
		t.Fatalf("partial ParseStatus = %q, want %q", p2.ParseStatus, ParseStatusPartial)
	}
	if p2.AddressSource != AddressSourceRegisters {
		t.Fatalf("partial AddressSource = %q, want %q", p2.AddressSource, AddressSourceRegisters)
	}
	if !reflect.DeepEqual(p2.Addresses, []string{"0x400d7777"}) {
		t.Fatalf("partial Addresses = %v, want [0x400d7777]", p2.Addresses)
	}

	// |<-CONTINUES marks partial status.
	contLog := "Guru Meditation Error: Core  0 panic'ed (LoadProhibited).\nBacktrace: 0x400d1111:0x3ffb1000 |<-CONTINUES\n"
	p3, err := Parse(contLog, ParseOptions{})
	if err != nil {
		t.Fatalf("Parse(continues) error = %v", err)
	}
	if p3.ParseStatus != ParseStatusPartial {
		t.Fatalf("continues ParseStatus = %q, want %q", p3.ParseStatus, ParseStatusPartial)
	}
}

func TestParse_ESP32RISCV(t *testing.T) {
	t.Run("esp32c3 load fault with 2-byte aligned candidates", func(t *testing.T) {
		raw := loadCrashFixture(t, "esp32c3_riscv_load_fault.txt")
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.Arch != domain.ArchESP32RISCV {
			t.Fatalf("Arch = %q, want %q", parsed.Arch, domain.ArchESP32RISCV)
		}
		if parsed.ChipHint != "esp32c3" {
			t.Fatalf("ChipHint = %q, want %q", parsed.ChipHint, "esp32c3")
		}
		if parsed.Type != CrashTypeGuruMeditation {
			t.Fatalf("Type = %q, want %q", parsed.Type, CrashTypeGuruMeditation)
		}
		if parsed.CoreID == nil || *parsed.CoreID != 0 {
			t.Fatalf("CoreID = %v, want 0", parsed.CoreID)
		}
		if parsed.PC != "0x42001236" {
			t.Fatalf("PC = %q, want %q", parsed.PC, "0x42001236")
		}
		if parsed.FaultAddr != "0x0000000c" {
			t.Fatalf("FaultAddr = %q, want %q", parsed.FaultAddr, "0x0000000c")
		}
		if parsed.AddressSource != AddressSourceStackScan {
			t.Fatalf("AddressSource = %q, want %q", parsed.AddressSource, AddressSourceStackScan)
		}
		if parsed.ParseStatus != ParseStatusComplete {
			t.Fatalf("ParseStatus = %q, want %q", parsed.ParseStatus, ParseStatusComplete)
		}
		// 0x42001236 (MEPC), 0x42001402 (RA), then stack words (2-byte aligned, odd 0x420018a3 & exclusive upper bound 0x403e0000 excluded).
		want := []string{
			"0x42001236",
			"0x42001402",
			"0x420018a2",
			"0x40380102",
			"0x40001234",
			"0x42002010",
			"0x4037c000",
			"0x42003040",
		}
		if !reflect.DeepEqual(parsed.Addresses, want) {
			t.Fatalf("Addresses = %v, want %v", parsed.Addresses, want)
		}
	})

	t.Run("esp32c6 bare hex words exclude leading stack offset", func(t *testing.T) {
		raw := loadCrashFixture(t, "esp32c6_riscv_illegal_instr.txt")
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.Arch != domain.ArchESP32RISCV || parsed.ChipHint != "esp32c6" {
			t.Fatalf("Arch/ChipHint = %q/%q, want esp32_riscv/esp32c6", parsed.Arch, parsed.ChipHint)
		}
		// 40812000 is the leading stack-offset token before ':' and MUST NOT appear.
		// 40380100 is not in esp32c6 executable range; 4200b001 is odd; 40880000 is exclusive upper bound.
		want := []string{"0x4200a102", "0x40801234", "0x4200a206", "0x40802400", "0x40001236", "0x4200b004"}
		if !reflect.DeepEqual(parsed.Addresses, want) {
			t.Fatalf("Addresses = %v, want %v", parsed.Addresses, want)
		}
	})

	t.Run("esp32h2 and esp32p4 executable ranges", func(t *testing.T) {
		h2Log := "ESP-ROM:esp32h2-20221101\nGuru Meditation Error: Core  0 panic'ed (Load access fault).\nMEPC    : 0x42000002  RA      : 0x40800004  MCAUSE  : 0x00000005  MTVAL   : 0x00000000\nStack memory:\n40810000: 0x427ffffe 0x42800000 0x4001fffe 0x40020000 0x4084fffe 0x40850000\n"
		pH2, err := Parse(h2Log, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse(h2) error = %v", err)
		}
		wantH2 := []string{"0x42000002", "0x40800004", "0x427ffffe", "0x4001fffe", "0x4084fffe"}
		if !reflect.DeepEqual(pH2.Addresses, wantH2) {
			t.Fatalf("h2 Addresses = %v, want %v", pH2.Addresses, wantH2)
		}

		p4Log := "ESP-ROM:esp32p4-20230601\nGuru Meditation Error: Core  0 panic'ed (Store/AMO access fault).\nMEPC    : 0x40000102  RA      : 0x4ff00104  MCAUSE  : 0x00000007  MTVAL   : 0x00000000\nStack memory:\n4ff20000: 0x48000106 0x4fc00108 0x4fc20000 0x4ffc0000\n"
		pP4, err := Parse(p4Log, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse(p4) error = %v", err)
		}
		wantP4 := []string{"0x40000102", "0x4ff00104", "0x48000106", "0x4fc00108"}
		if !reflect.DeepEqual(pP4.Addresses, wantP4) {
			t.Fatalf("p4 Addresses = %v, want %v", pP4.Addresses, wantP4)
		}
	})

	t.Run("missing stack memory marks partial and uses mcause fallback", func(t *testing.T) {
		noStack := "Guru Meditation Error: Core  0 panic'ed (unknown).\nMEPC    : 0x42001002  RA      : 0x42001010  MCAUSE  : 0x00000002  MTVAL   : 0x00000000\n"
		parsed, err := Parse(noStack, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.Arch != domain.ArchESP32RISCV {
			t.Fatalf("Arch = %q, want %q", parsed.Arch, domain.ArchESP32RISCV)
		}
		if parsed.ParseStatus != ParseStatusPartial {
			t.Fatalf("ParseStatus = %q, want %q", parsed.ParseStatus, ParseStatusPartial)
		}
		if parsed.AddressSource != AddressSourceRegisters {
			t.Fatalf("AddressSource = %q, want %q", parsed.AddressSource, AddressSourceRegisters)
		}
		if !strings.Contains(parsed.ExceptionDetail, "Illegal instruction") {
			t.Fatalf("ExceptionDetail = %q, want Illegal instruction", parsed.ExceptionDetail)
		}
	})
}

func TestParse_ESP8266(t *testing.T) {
	t.Run("exception 28 with stack dump preserves byte-aligned addresses", func(t *testing.T) {
		raw := loadCrashFixture(t, "esp8266_exception28_stack.txt")
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.Type != CrashTypeESP8266Exception {
			t.Fatalf("Type = %q, want %q", parsed.Type, CrashTypeESP8266Exception)
		}
		if parsed.Arch != domain.ArchESP8266Xtensa {
			t.Fatalf("Arch = %q, want %q", parsed.Arch, domain.ArchESP8266Xtensa)
		}
		if parsed.ExceptionCode == nil || *parsed.ExceptionCode != 28 {
			t.Fatalf("ExceptionCode = %v, want 28", parsed.ExceptionCode)
		}
		if parsed.ExceptionReason != "LoadProhibited" {
			t.Fatalf("ExceptionReason = %q, want LoadProhibited", parsed.ExceptionReason)
		}
		if parsed.PC != "0x40201235" || parsed.FaultAddr != "0x00000010" {
			t.Fatalf("PC/FaultAddr = %q/%q, want 0x40201235/0x00000010", parsed.PC, parsed.FaultAddr)
		}
		if parsed.AddressSource != AddressSourceStackScan {
			t.Fatalf("AddressSource = %q, want %q", parsed.AddressSource, AddressSourceStackScan)
		}
		if parsed.ParseStatus != ParseStatusComplete {
			t.Fatalf("ParseStatus = %q, want %q", parsed.ParseStatus, ParseStatusComplete)
		}
		// Odd addresses 0x40201235, 0x40201567, 0x40100401, 0x40001203 MUST be preserved (byte-aligned!).
		// Exclusive upper bounds 0x40300000 and 0x40110000 MUST be excluded.
		want := []string{"0x40201235", "0x40201567", "0x40100401", "0x4020189a", "0x40001203", "0x40201abc"}
		if !reflect.DeepEqual(parsed.Addresses, want) {
			t.Fatalf("Addresses = %v, want %v", parsed.Addresses, want)
		}
	})

	t.Run("exception 0 truncated stack emits exception_code 0 in JSON and partial status", func(t *testing.T) {
		raw := loadCrashFixture(t, "partial_truncated_esp8266.txt")
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.ExceptionCode == nil || *parsed.ExceptionCode != 0 {
			t.Fatalf("ExceptionCode = %v, want 0", parsed.ExceptionCode)
		}
		if parsed.ExceptionReason != "IllegalInstruction" {
			t.Fatalf("ExceptionReason = %q, want IllegalInstruction", parsed.ExceptionReason)
		}
		if parsed.ParseStatus != ParseStatusPartial {
			t.Fatalf("ParseStatus = %q, want %q", parsed.ParseStatus, ParseStatusPartial)
		}
		if len(parsed.Warnings) == 0 {
			t.Fatalf("expected truncation warning")
		}
		want := []string{"0x40204444", "0x40204555", "0x40204666"}
		if !reflect.DeepEqual(parsed.Addresses, want) {
			t.Fatalf("Addresses = %v, want %v", parsed.Addresses, want)
		}

		encoded, err := json.Marshal(parsed)
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		if !strings.Contains(string(encoded), `"exception_code":0`) {
			t.Fatalf("JSON output omitted exception_code:0: %s", encoded)
		}
	})

	t.Run("all exception codes 0..29 mapped", func(t *testing.T) {
		for code := 0; code <= 29; code++ {
			if esp8266ExceptionCause(code) == "" {
				t.Fatalf("missing cause description for ESP8266 exception %d", code)
			}
		}
		if got := esp8266ExceptionCause(29); got != "StoreProhibited" {
			t.Fatalf("code 29 = %q, want StoreProhibited", got)
		}
	})
}

func TestParse_WatchdogsAndBanners(t *testing.T) {
	t.Run("task wdt preserves root cause and starving tasks only", func(t *testing.T) {
		raw := loadCrashFixture(t, "esp32_task_wdt.txt")
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.Type != CrashTypeTaskWDT {
			t.Fatalf("Type = %q, want %q", parsed.Type, CrashTypeTaskWDT)
		}
		if parsed.TotalCrashBlocks != 1 {
			t.Fatalf("TotalCrashBlocks = %d, want 1", parsed.TotalCrashBlocks)
		}
		wantTasks := []string{"IDLE0", "loopTask"}
		if !reflect.DeepEqual(parsed.StarvingTasks, wantTasks) {
			t.Fatalf("StarvingTasks = %v, want %v", parsed.StarvingTasks, wantTasks)
		}
		wantAddrs := []string{"0x400d5500", "0x400d5612", "0x40089012"}
		if !reflect.DeepEqual(parsed.Addresses, wantAddrs) {
			t.Fatalf("Addresses = %v, want %v", parsed.Addresses, wantAddrs)
		}
		if parsed.PC != "0x400d5500" {
			t.Fatalf("PC = %q, want 0x400d5500", parsed.PC)
		}
	})

	t.Run("task wdt starving tasks deduplicated, capped at 64, warned once, and O(N) on large logs", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("Task watchdog got triggered. The following tasks/users did not reset the watchdog in time:\n")
		// Leading duplicate to verify first-seen ordering and dedupe before cap.
		b.WriteString(" - task00000 (CPU 0)\n")
		b.WriteString(" - task00000 (CPU 1)\n")
		const totalUnique = 120000
		for i := 0; i < totalUnique && b.Len() < MaxCrashLogBytes-128; i++ {
			b.WriteByte('-')
			b.WriteByte('t')
			b.WriteString(pad6(i))
			b.WriteByte('\n')
		}
		b.WriteString("Tasks currently running:\nCPU 0: idle\n")

		parsed, err := Parse(b.String(), ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if len(parsed.StarvingTasks) != maxStarvingTasks {
			t.Fatalf("len(StarvingTasks) = %d, want %d", len(parsed.StarvingTasks), maxStarvingTasks)
		}
		if parsed.StarvingTasks[0] != "task00000" || parsed.StarvingTasks[1] != "t000000" || parsed.StarvingTasks[maxStarvingTasks-1] != "t000062" {
			t.Fatalf("unexpected ordering: first=%q second=%q last=%q",
				parsed.StarvingTasks[0], parsed.StarvingTasks[1], parsed.StarvingTasks[maxStarvingTasks-1])
		}
		warnCount := 0
		for _, w := range parsed.Warnings {
			if strings.Contains(strings.ToLower(w), "starving tasks") {
				warnCount++
			}
		}
		if warnCount != 1 {
			t.Fatalf("expected exactly 1 starving tasks truncation warning, got %d (%v)", warnCount, parsed.Warnings)
		}
	})

	t.Run("interrupt wdt extracts core id and backtrace", func(t *testing.T) {
		raw := loadCrashFixture(t, "esp32_interrupt_wdt.txt")
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.Type != CrashTypeInterruptWDT {
			t.Fatalf("Type = %q, want %q", parsed.Type, CrashTypeInterruptWDT)
		}
		if parsed.CoreID == nil || *parsed.CoreID != 1 {
			t.Fatalf("CoreID = %v, want 1", parsed.CoreID)
		}
		wantAddrs := []string{"0x40083453", "0x400d20fd"}
		if !reflect.DeepEqual(parsed.Addresses, wantAddrs) {
			t.Fatalf("Addresses = %v, want %v", parsed.Addresses, wantAddrs)
		}
	})

	t.Run("brownout returns zero addresses", func(t *testing.T) {
		raw := loadCrashFixture(t, "esp32_brownout.txt")
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.Type != CrashTypeBrownout {
			t.Fatalf("Type = %q, want %q", parsed.Type, CrashTypeBrownout)
		}
		if len(parsed.Addresses) != 0 || parsed.AddressSource != AddressSourceNone {
			t.Fatalf("expected no addresses, got %v (%q)", parsed.Addresses, parsed.AddressSource)
		}
	})

	t.Run("heap corruption followed by assert stays single block", func(t *testing.T) {
		raw := loadCrashFixture(t, "esp32_heap_assert.txt")
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.TotalCrashBlocks != 1 {
			t.Fatalf("TotalCrashBlocks = %d, want 1", parsed.TotalCrashBlocks)
		}
		if parsed.Type != CrashTypeHeapCorruption {
			t.Fatalf("Type = %q, want %q", parsed.Type, CrashTypeHeapCorruption)
		}
		wantAddrs := []string{"0x40082222", "0x40083333", "0x400d4444"}
		if !reflect.DeepEqual(parsed.Addresses, wantAddrs) {
			t.Fatalf("Addresses = %v, want %v", parsed.Addresses, wantAddrs)
		}
	})

	t.Run("assert failed standalone", func(t *testing.T) {
		raw := "assertion \"ptr != NULL\" failed: file \"main.c\", line 42\nBacktrace: 0x400d1234:0x3ffb1000\n"
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.Type != CrashTypeAssertFailed {
			t.Fatalf("Type = %q, want %q", parsed.Type, CrashTypeAssertFailed)
		}
	})

	t.Run("esp8266 soft wdt and hw wdt distinct", func(t *testing.T) {
		rawSoft := loadCrashFixture(t, "esp8266_soft_wdt.txt")
		pSoft, err := Parse(rawSoft, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse(soft) error = %v", err)
		}
		if pSoft.Type != CrashTypeESP8266SoftWDT || pSoft.Arch != domain.ArchESP8266Xtensa {
			t.Fatalf("soft Type/Arch = %q/%q", pSoft.Type, pSoft.Arch)
		}
		wantSoft := []string{"0x40202222", "0x40203333"}
		if !reflect.DeepEqual(pSoft.Addresses, wantSoft) {
			t.Fatalf("soft Addresses = %v, want %v", pSoft.Addresses, wantSoft)
		}

		pHW, err := Parse("wdt reset\nload 0x4010f000, len 3584\n", ParseOptions{})
		if err != nil {
			t.Fatalf("Parse(hw) error = %v", err)
		}
		if pHW.Type != CrashTypeESP8266HWWDT || pHW.Arch != domain.ArchESP8266Xtensa {
			t.Fatalf("hw Type/Arch = %q/%q", pHW.Type, pHW.Arch)
		}
	})
}

func TestParse_MultiCrashErrorsCapsAndFQBN(t *testing.T) {
	t.Run("multi-crash noisy log with ANSI escapes selects latest", func(t *testing.T) {
		raw := loadCrashFixture(t, "esp32_multi_crash_noisy.txt")
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.TotalCrashBlocks != 3 {
			t.Fatalf("TotalCrashBlocks = %d, want 3", parsed.TotalCrashBlocks)
		}
		if parsed.CoreID == nil || *parsed.CoreID != 1 {
			t.Fatalf("CoreID = %v, want 1", parsed.CoreID)
		}
		if parsed.ExceptionReason != "LoadProhibited" {
			t.Fatalf("ExceptionReason = %q, want LoadProhibited", parsed.ExceptionReason)
		}
		if strings.Contains(parsed.RawExcerpt, "\x1b[") {
			t.Fatalf("ANSI escape sequence leaked into RawExcerpt: %q", parsed.RawExcerpt)
		}
		if !reflect.DeepEqual(parsed.Addresses, []string{"0x400d9999", "0x400d8885"}) {
			t.Fatalf("Addresses = %v, want [0x400d9999 0x400d8885]", parsed.Addresses)
		}
	})

	t.Run("empty and non-crash logs return exact DoctorError codes", func(t *testing.T) {
		if _, err := Parse("   \r\n\t ", ParseOptions{}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("empty err = %v, want ErrValidation", err)
		}
		if _, err := Parse("Hello world\nSensor=42\n", ParseOptions{}); !domain.IsCode(err, domain.ErrCrashNotDetected) {
			t.Fatalf("no-crash err = %v, want ErrCrashNotDetected", err)
		}
	})

	t.Run("deduplicates and caps candidate addresses at 64", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("Guru Meditation Error: Core  0 panic'ed (LoadProhibited).\nBacktrace:")
		for i := 0; i < 80; i++ {
			addr := uint32(0x400d0000 + i*4)
			b.WriteString(" 0x")
			b.WriteString(strings.ToUpper(hex8(addr)))
			b.WriteString(":0x3ffb1000")
			// Add duplicate of first few entries.
			if i < 5 {
				b.WriteString(" 0x")
				b.WriteString(hex8(addr))
				b.WriteString(":0x3ffb1000")
			}
		}
		b.WriteByte('\n')
		parsed, err := Parse(b.String(), ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if len(parsed.Addresses) != MaxCandidateAddresses {
			t.Fatalf("len(Addresses) = %d, want %d", len(parsed.Addresses), MaxCandidateAddresses)
		}
		if parsed.Addresses[0] != "0x400d0000" {
			t.Fatalf("first addr = %q, want 0x400d0000", parsed.Addresses[0])
		}
		if len(parsed.Warnings) == 0 {
			t.Fatalf("expected truncation warning for > 64 addresses")
		}
	})

	t.Run("caps raw log to trailing 1 MiB window", func(t *testing.T) {
		prefix := strings.Repeat("noise line for padding\n", (MaxCrashLogBytes/23)+200)
		tail := "Guru Meditation Error: Core  0 panic'ed (LoadProhibited).\nBacktrace: 0x400d1234:0x3ffb1000\n"
		parsed, err := Parse(prefix+tail, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if len(parsed.Warnings) == 0 {
			t.Fatalf("expected trailing-window warning")
		}
		if !reflect.DeepEqual(parsed.Addresses, []string{"0x400d1234"}) {
			t.Fatalf("Addresses = %v, want [0x400d1234]", parsed.Addresses)
		}
	})

	t.Run("tail slice stays valid UTF-8", func(t *testing.T) {
		// Pad with multi-byte rune and NO internal newline so MaxCrashLogBytes slice lands mid-rune
		// and directly reaches the RawExcerpt without being skipped by newline alignment.
		tail := "x" + strings.Repeat("é", MaxCrashLogBytes/2+10) + " Guru Meditation Error: Core 0 panic'ed (LoadProhibited).\n"
		parsed, err := Parse(tail, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if !utf8.ValidString(parsed.RawExcerpt) {
			t.Fatalf("RawExcerpt contains invalid UTF-8 after tail slicing")
		}
	})

	t.Run("bounds ExceptionReason and ExceptionDetail to 1024 bytes", func(t *testing.T) {
		huge := strings.Repeat("X", 2048)
		raw := "Guru Meditation Error: Core 0 panic'ed (" + huge + ").\nCORRUPT HEAP: " + huge + "\n"
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if len(parsed.ExceptionReason) > 1024 {
			t.Fatalf("ExceptionReason len = %d, want <= 1024", len(parsed.ExceptionReason))
		}
		if len(parsed.ExceptionDetail) > 1024 {
			t.Fatalf("ExceptionDetail len = %d, want <= 1024", len(parsed.ExceptionDetail))
		}
	})

	t.Run("anchored task WDT bullet ignores hyphenated words like ESP-IDF", func(t *testing.T) {
		raw := "E (1234) task_wdt: Task watchdog got triggered. The following tasks did not reset the watchdog in time:\n" +
			"E (1234) task_wdt:  - IDLE0 (CPU 0)\n" +
			"E (1234) task_wdt: ESP-IDF version v5.1\n" +
			"E (1234) task_wdt: Aborting.\n"
		parsed, err := Parse(raw, ParseOptions{})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if !reflect.DeepEqual(parsed.StarvingTasks, []string{"IDLE0"}) {
			t.Fatalf("StarvingTasks = %v, want [IDLE0]", parsed.StarvingTasks)
		}
	})

	t.Run("InferArchAndChipFromFQBN", func(t *testing.T) {
		cases := []struct {
			fqbn     string
			wantArch domain.Arch
			wantChip string
		}{
			{"esp32:esp32:esp32", domain.ArchESP32Xtensa, "esp32"},
			{"esp32:esp32:esp32s2", domain.ArchESP32Xtensa, "esp32s2"},
			{"esp32:esp32:esp32s3", domain.ArchESP32Xtensa, "esp32s3"},
			{"esp32:esp32:esp32c2", domain.ArchESP32RISCV, "esp32c2"},
			{"esp32:esp32:esp32c3", domain.ArchESP32RISCV, "esp32c3"},
			{"esp32:esp32:esp32c5", domain.ArchESP32RISCV, "esp32c5"},
			{"esp32:esp32:esp32c6", domain.ArchESP32RISCV, "esp32c6"},
			{"esp32:esp32:esp32h2", domain.ArchESP32RISCV, "esp32h2"},
			{"esp32:esp32:esp32p4", domain.ArchESP32RISCV, "esp32p4"},
			{"esp32:esp32:lolin_c3_mini", domain.ArchESP32RISCV, "esp32c3"},
			{"esp8266:esp8266:nodemcuv2", domain.ArchESP8266Xtensa, "esp8266"},
			{"arduino:avr:uno", domain.ArchAVR, "avr"},
			{"", domain.ArchUnknown, ""},
		}
		for _, tc := range cases {
			arch, chip := InferArchAndChipFromFQBN(tc.fqbn)
			if arch != tc.wantArch || chip != tc.wantChip {
				t.Errorf("InferArchAndChipFromFQBN(%q) = (%q, %q), want (%q, %q)",
					tc.fqbn, arch, chip, tc.wantArch, tc.wantChip)
			}
		}
	})
}

func hex8(v uint32) string {
	const digits = "0123456789abcdef"
	buf := make([]byte, 8)
	for i := 7; i >= 0; i-- {
		buf[i] = digits[v&0xf]
		v >>= 4
	}
	return string(buf)
}

func pad6(n int) string {
	buf := [6]byte{'0', '0', '0', '0', '0', '0'}
	for i := 5; i >= 0 && n > 0; i-- {
		buf[i] = byte('0' + (n % 10))
		n /= 10
	}
	return string(buf[:])
}
