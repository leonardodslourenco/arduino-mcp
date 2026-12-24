package serialmon

import (
	"bytes"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

func TestAnalyze_BootLoop(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	t.Run("normal single ESP32 boot does not trigger", func(t *testing.T) {
		entries := []LogEntry{
			{Seq: 1, Timestamp: t0, Text: "ESP-ROM:esp32s3-20210327"},
			{Seq: 2, Timestamp: t0.Add(20 * time.Millisecond), Text: "ets Jul 29 2019 12:21:46"},
			{Seq: 3, Timestamp: t0.Add(40 * time.Millisecond), Text: "rst:0x1 (POWERON_RESET),boot:0x13 (SPI_FAST_FLASH_BOOT)"},
			{Seq: 4, Timestamp: t0.Add(500 * time.Millisecond), Text: "setup complete"},
		}
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:       t0.Add(2 * time.Second),
			PortState: domain.PortStateMonitoring,
			Entries:   entries,
		})
		if rep.BootLoop.Detected {
			t.Fatalf("expected normal single boot NOT to trigger boot loop, got %+v", rep.BootLoop)
		}
		if rep.BootLoop.EventCount != 1 {
			t.Fatalf("expected coalesced EventCount=1, got %d", rep.BootLoop.EventCount)
		}
	})

	t.Run("3 coalesced boots in 30s triggers boot loop", func(t *testing.T) {
		var entries []LogEntry
		seq := uint64(0)
		for i := 0; i < 3; i++ {
			base := t0.Add(time.Duration(i*5) * time.Second)
			seq++
			entries = append(entries, LogEntry{Seq: seq, Timestamp: base, Text: "ESP-ROM:esp32s3-20210327"})
			seq++
			entries = append(entries, LogEntry{Seq: seq, Timestamp: base.Add(30 * time.Millisecond), Text: "ets Jul 29 2019 12:21:46"})
			seq++
			entries = append(entries, LogEntry{Seq: seq, Timestamp: base.Add(60 * time.Millisecond), Text: "rst:0xc (SW_CPU_RESET),boot:0x13"})
		}
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:       t0.Add(15 * time.Second),
			PortState: domain.PortStateMonitoring,
			Entries:   entries,
		})
		if !rep.BootLoop.Detected || rep.BootLoop.EventCount != 3 {
			t.Fatalf("expected boot loop with 3 events, got %+v", rep.BootLoop)
		}
	})

	t.Run("repeated same boot sub-signature within 1s counts separately", func(t *testing.T) {
		entries := []LogEntry{
			{Seq: 1, Timestamp: t0, Text: "rst:0x10 (RTCWDT_RTC_RESET)"},
			{Seq: 2, Timestamp: t0.Add(200 * time.Millisecond), Text: "rst:0x10 (RTCWDT_RTC_RESET)"},
			{Seq: 3, Timestamp: t0.Add(400 * time.Millisecond), Text: "rst:0x10 (RTCWDT_RTC_RESET)"},
		}
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:       t0.Add(1 * time.Second),
			PortState: domain.PortStateMonitoring,
			Entries:   entries,
		})
		if !rep.BootLoop.Detected || rep.BootLoop.EventCount != 3 {
			t.Fatalf("expected 3 separate rst events, got %+v", rep.BootLoop)
		}
	})

	t.Run("entries outside sliding window are excluded", func(t *testing.T) {
		entries := []LogEntry{
			{Seq: 1, Timestamp: t0, Text: "Guru Meditation Error: Core 1 panic'ed"},
			{Seq: 2, Timestamp: t0.Add(35 * time.Second), Text: "wdt reset"},
			{Seq: 3, Timestamp: t0.Add(40 * time.Second), Text: "Brownout detector was triggered"},
		}
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:       t0.Add(42 * time.Second),
			PortState: domain.PortStateMonitoring,
			Entries:   entries,
		})
		if rep.BootLoop.Detected || rep.BootLoop.EventCount != 2 {
			t.Fatalf("expected only 2 events inside 30s window, got %+v", rep.BootLoop)
		}
	})
}

func TestAnalyze_WrongBaud(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	t.Run("below 64 bytes does not trigger", func(t *testing.T) {
		raw := bytes.Repeat([]byte{0xff}, 63)
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:            t0,
			ConfiguredBaud: 115200,
			RawTail:        raw,
		})
		if rep.WrongBaud.Detected {
			t.Fatalf("expected <64 bytes not to trigger, got %+v", rep.WrongBaud)
		}
	})

	t.Run("exact boundary 35 percent does not trigger", func(t *testing.T) {
		raw := append(bytes.Repeat([]byte{0xff}, 35), bytes.Repeat([]byte("A"), 65)...)
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:            t0,
			ConfiguredBaud: 115200,
			RawTail:        raw,
		})
		if rep.WrongBaud.Detected {
			t.Fatalf("expected 35%% bad ratio (not strictly >) not to trigger, got %+v", rep.WrongBaud)
		}
	})

	t.Run("36 percent triggers and excludes configured baud", func(t *testing.T) {
		raw := append(bytes.Repeat([]byte{0xff}, 36), bytes.Repeat([]byte("A"), 64)...)
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:            t0,
			ConfiguredBaud: 115200,
			RawTail:        raw,
		})
		if !rep.WrongBaud.Detected {
			t.Fatalf("expected 36%% bad ratio to trigger, got %+v", rep.WrongBaud)
		}
		if slices.Contains(rep.WrongBaud.SuggestedBauds, 115200) {
			t.Fatalf("suggested bauds must exclude configured baud 115200: %v", rep.WrongBaud.SuggestedBauds)
		}
		for _, expected := range []int{74880, 9600, 460800, 921600} {
			if !slices.Contains(rep.WrongBaud.SuggestedBauds, expected) {
				t.Fatalf("expected suggested baud %d in %v", expected, rep.WrongBaud.SuggestedBauds)
			}
		}
	})

	t.Run("ANSI CSI sequences are excluded", func(t *testing.T) {
		line := "\x1b[0;32mI (1234) wifi: connected\x1b[0m\r\n"
		raw := []byte(strings.Repeat(line, 5))
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:            t0,
			ConfiguredBaud: 115200,
			RawTail:        raw,
		})
		if rep.WrongBaud.Detected || rep.WrongBaud.BadBytes != 0 {
			t.Fatalf("expected ANSI CSI colored output to have 0 bad bytes, got %+v", rep.WrongBaud)
		}
	})

	t.Run("wrapped UTF-8 leading continuation bytes are tolerated", func(t *testing.T) {
		// Simulate wrap landing mid-UTF-8 rune (2 trailing continuation bytes + valid UTF-8 text).
		raw := append([]byte{0x80, 0x80}, []byte(strings.Repeat("temperatura: 23°C\r\n", 5))...)
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:            t0,
			ConfiguredBaud: 115200,
			RawTail:        raw,
			RawTailWrapped: true,
		})
		if rep.WrongBaud.Detected || rep.WrongBaud.BadBytes != 0 {
			t.Fatalf("expected wrapped UTF-8 boundary to be tolerated, got %+v", rep.WrongBaud)
		}
	})
}

func TestAnalyze_Silence(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	t.Run("closed port never triggers silence", func(t *testing.T) {
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:              t0.Add(1 * time.Minute),
			PortState:        domain.PortStateClosed,
			MonitorStartedAt: t0,
		})
		if rep.Silence.Detected {
			t.Fatalf("expected closed port not to report silence")
		}
	})

	t.Run("baseline uses monitorStartedAt when no bytes received", func(t *testing.T) {
		repShort := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:              t0.Add(4999 * time.Millisecond),
			PortState:        domain.PortStateMonitoring,
			MonitorStartedAt: t0,
		})
		if repShort.Silence.Detected {
			t.Fatalf("expected 4999ms not to trigger 5s silence")
		}

		repExact := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:              t0.Add(5 * time.Second),
			PortState:        domain.PortStateMonitoring,
			MonitorStartedAt: t0,
		})
		if !repExact.Silence.Detected {
			t.Fatalf("expected 5s silence to trigger, got %+v", repExact.Silence)
		}
		if len(repExact.Silence.ProbableCauses) == 0 || len(repExact.Silence.NextSteps) == 0 {
			t.Fatalf("expected probable causes and next steps, got %+v", repExact.Silence)
		}
	})

	t.Run("baseline uses max(lastByteAt, monitorStartedAt)", func(t *testing.T) {
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:              t0.Add(12 * time.Second),
			PortState:        domain.PortStateMonitoring,
			MonitorStartedAt: t0,
			LastByteAt:       t0.Add(10 * time.Second),
			TotalBytes:       128,
		})
		if rep.Silence.Detected {
			t.Fatalf("expected 2s since last byte not to trigger silence, got %+v", rep.Silence)
		}

		repSilent := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:              t0.Add(15 * time.Second),
			PortState:        domain.PortStateMonitoring,
			MonitorStartedAt: t0,
			LastByteAt:       t0.Add(10 * time.Second),
			TotalBytes:       128,
		})
		if !repSilent.Silence.Detected {
			t.Fatalf("expected 5s since last byte to trigger silence, got %+v", repSilent.Silence)
		}
	})
}

func TestAnalyze_CrashMarker(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	t.Run("no crash markers in normal output", func(t *testing.T) {
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:       t0,
			PortState: domain.PortStateMonitoring,
			Entries: []LogEntry{
				{Seq: 1, Timestamp: t0, Text: "WiFi connected"},
				{Seq: 2, Timestamp: t0, Text: "HTTP server started"},
			},
		})
		if rep.CrashMarker.Detected {
			t.Fatalf("expected no crash marker, got %+v", rep.CrashMarker)
		}
	})

	t.Run("detects Guru Meditation and Backtrace recommending crash_decode", func(t *testing.T) {
		rep := Analyze("COM5", HeuristicsConfig{}, AnalysisInput{
			Now:       t0,
			PortState: domain.PortStateMonitoring,
			Entries: []LogEntry{
				{Seq: 1, Timestamp: t0, Text: "Guru Meditation Error: Core  1 panic'ed (LoadProhibited)."},
				{Seq: 2, Timestamp: t0, Text: "Backtrace: 0x400d1234:0x3ffb1230"},
			},
		})
		if !rep.CrashMarker.Detected || rep.CrashMarker.LatestSeq != 2 {
			t.Fatalf("expected crash marker at seq 2, got %+v", rep.CrashMarker)
		}
		if !strings.Contains(rep.CrashMarker.Recommendation, "crash_decode") {
			t.Fatalf("expected recommendation to mention crash_decode, got %q", rep.CrashMarker.Recommendation)
		}
	})
}

func TestNormalizeHeuristicsConfig_NaNAndInf(t *testing.T) {
	nanCfg := NormalizeHeuristicsConfig(HeuristicsConfig{WrongBaudBadRatio: math.NaN()})
	if nanCfg.WrongBaudBadRatio != DefaultWrongBaudBadRatio {
		t.Fatalf("NaN WrongBaudBadRatio = %v, want %v", nanCfg.WrongBaudBadRatio, DefaultWrongBaudBadRatio)
	}
	infCfg := NormalizeHeuristicsConfig(HeuristicsConfig{WrongBaudBadRatio: math.Inf(1)})
	if infCfg.WrongBaudBadRatio != DefaultWrongBaudBadRatio {
		t.Fatalf("Inf WrongBaudBadRatio = %v, want %v", infCfg.WrongBaudBadRatio, DefaultWrongBaudBadRatio)
	}
}
