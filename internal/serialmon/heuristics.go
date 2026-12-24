package serialmon

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

const (
	DefaultBootLoopThreshold = 3
	DefaultBootLoopWindow    = 30 * time.Second
	DefaultBootEventCoalesce = 1 * time.Second
	DefaultWrongBaudMinBytes = 64
	DefaultWrongBaudBadRatio = 0.35
	DefaultSilenceThreshold  = 5 * time.Second
)

var (
	commonBaudRates = []int{74880, 115200, 9600, 460800, 921600}

	ansiCSIRegex    = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	etsBootRegex    = regexp.MustCompile(`(?i)\bets\s+(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)\b`)
	exceptionRegex  = regexp.MustCompile(`\bException\s*\(\d+\)`)
	rstCauseRegex   = regexp.MustCompile(`(?i)\brst\s+cause:\s*\d+`)
	bootRstHexRegex = regexp.MustCompile(`(?i)\brst:0x[0-9a-f]+`)
)

// HeuristicsConfig configures thresholds for serial diagnostic analyzers.
type HeuristicsConfig struct {
	BootLoopThreshold int
	BootLoopWindow    time.Duration
	BootEventCoalesce time.Duration
	WrongBaudMinBytes int
	WrongBaudBadRatio float64
	SilenceThreshold  time.Duration
}

// NormalizeHeuristicsConfig fills unset or invalid heuristic thresholds with defaults.
func NormalizeHeuristicsConfig(cfg HeuristicsConfig) HeuristicsConfig {
	if cfg.BootLoopThreshold <= 0 {
		cfg.BootLoopThreshold = DefaultBootLoopThreshold
	}
	if cfg.BootLoopWindow <= 0 {
		cfg.BootLoopWindow = DefaultBootLoopWindow
	}
	if cfg.BootEventCoalesce <= 0 {
		cfg.BootEventCoalesce = DefaultBootEventCoalesce
	}
	if cfg.WrongBaudMinBytes <= 0 {
		cfg.WrongBaudMinBytes = DefaultWrongBaudMinBytes
	}
	if math.IsNaN(cfg.WrongBaudBadRatio) || math.IsInf(cfg.WrongBaudBadRatio, 0) || cfg.WrongBaudBadRatio <= 0 || cfg.WrongBaudBadRatio >= 1 {
		cfg.WrongBaudBadRatio = DefaultWrongBaudBadRatio
	}
	if cfg.SilenceThreshold <= 0 {
		cfg.SilenceThreshold = DefaultSilenceThreshold
	}
	return cfg
}

// AnalysisInput holds the point-in-time snapshot analyzed by Analyze.
type AnalysisInput struct {
	Now              time.Time
	PortState        domain.PortState
	ConfiguredBaud   int
	MonitorStartedAt time.Time
	LastByteAt       time.Time
	TotalBytes       uint64
	Entries          []LogEntry
	RawTail          []byte
	RawTailWrapped   bool
}

// BootLoopReport describes whether repeated reset signatures indicate a boot loop.
type BootLoopReport struct {
	Detected   bool          `json:"detected"`
	EventCount int           `json:"event_count"`
	Window     time.Duration `json:"window"`
	Signatures []string      `json:"signatures,omitempty"`
	FirstSeen  time.Time     `json:"first_seen,omitempty"`
	LastSeen   time.Time     `json:"last_seen,omitempty"`
	Summary    string        `json:"summary,omitempty"`
}

// WrongBaudReport describes whether raw serial bytes suggest a baud-rate mismatch.
type WrongBaudReport struct {
	Detected       bool    `json:"detected"`
	SampleBytes    int     `json:"sample_bytes"`
	BadBytes       int     `json:"bad_bytes"`
	BadRatio       float64 `json:"bad_ratio"`
	ConfiguredBaud int     `json:"configured_baud,omitempty"`
	SuggestedBauds []int   `json:"suggested_bauds,omitempty"`
	Summary        string  `json:"summary,omitempty"`
}

// SilenceReport describes an active monitor receiving no bytes beyond the threshold.
type SilenceReport struct {
	Detected       bool          `json:"detected"`
	SilentDuration time.Duration `json:"silent_duration"`
	Threshold      time.Duration `json:"threshold"`
	ProbableCauses []string      `json:"probable_causes,omitempty"`
	NextSteps      []string      `json:"next_steps,omitempty"`
}

// CrashMarkerReport indicates whether crash or panic banners were detected in buffered logs.
type CrashMarkerReport struct {
	Detected       bool     `json:"detected"`
	Markers        []string `json:"markers,omitempty"`
	LatestSeq      uint64   `json:"latest_seq,omitempty"`
	Recommendation string   `json:"recommendation,omitempty"`
}

// DiagnoseReport aggregates all serial heuristic checks for a port snapshot.
type DiagnoseReport struct {
	Port        string            `json:"port"`
	State       domain.PortState  `json:"state"`
	CheckedAt   time.Time         `json:"checked_at"`
	BootLoop    BootLoopReport    `json:"boot_loop"`
	WrongBaud   WrongBaudReport   `json:"wrong_baud"`
	Silence     SilenceReport     `json:"silence"`
	CrashMarker CrashMarkerReport `json:"crash_marker"`
}

// Analyze evaluates boot-loop, wrong-baud, serial-silence, and crash-marker heuristics.
func Analyze(port string, cfg HeuristicsConfig, input AnalysisInput) DiagnoseReport {
	norm := NormalizeHeuristicsConfig(cfg)
	bootLoop, crashMarker := analyzeEntries(norm, input)
	return DiagnoseReport{
		Port:        port,
		State:       input.PortState,
		CheckedAt:   input.Now,
		BootLoop:    bootLoop,
		WrongBaud:   analyzeWrongBaud(norm, input),
		Silence:     analyzeSilence(norm, input),
		CrashMarker: crashMarker,
	}
}

type bootSigMatch struct {
	name      string
	bootGroup bool // true for coalescable boot-header sub-signatures (esp_rom, ets, rst)
}

func matchBootSignatureLower(line, lower string) (bootSigMatch, bool) {
	switch {
	case strings.Contains(lower, "esp-rom:"):
		return bootSigMatch{name: "esp_rom", bootGroup: true}, true
	case strings.Contains(lower, "ets") && etsBootRegex.MatchString(line):
		return bootSigMatch{name: "ets", bootGroup: true}, true
	case strings.Contains(lower, "rst:0x") && bootRstHexRegex.MatchString(line):
		return bootSigMatch{name: "rst", bootGroup: true}, true
	case strings.Contains(lower, "guru meditation error"):
		return bootSigMatch{name: "guru_meditation"}, true
	case strings.Contains(lower, "wdt reset"):
		return bootSigMatch{name: "wdt_reset"}, true
	case strings.Contains(lower, "task watchdog got triggered"):
		return bootSigMatch{name: "task_wdt"}, true
	case strings.Contains(lower, "interrupt wdt timeout"):
		return bootSigMatch{name: "int_wdt"}, true
	case strings.Contains(lower, "brownout"):
		return bootSigMatch{name: "brownout"}, true
	case strings.Contains(lower, "rst cause:") && rstCauseRegex.MatchString(line):
		return bootSigMatch{name: "rst_cause"}, true
	default:
		return bootSigMatch{}, false
	}
}

func analyzeEntries(cfg HeuristicsConfig, input AnalysisInput) (BootLoopReport, CrashMarkerReport) {
	bootRep := BootLoopReport{
		Window: cfg.BootLoopWindow,
	}
	var crashRep CrashMarkerReport

	var windowStart time.Time
	if !input.Now.IsZero() {
		windowStart = input.Now.Add(-cfg.BootLoopWindow)
	}

	var seenBootSig map[string]struct{}
	var sigOrder []string
	var lastBootGroupTime time.Time
	var groupSeen map[string]struct{}
	var seenCrash map[string]struct{}

	addCrash := func(name string, seq uint64) {
		if seenCrash == nil {
			seenCrash = make(map[string]struct{})
		}
		if _, exists := seenCrash[name]; !exists {
			seenCrash[name] = struct{}{}
			crashRep.Markers = append(crashRep.Markers, name)
		}
		if seq > crashRep.LatestSeq {
			crashRep.LatestSeq = seq
		}
		crashRep.Detected = true
	}

	for _, entry := range input.Entries {
		lower := strings.ToLower(entry.Text)

		// Boot-loop check (bounded to windowStart).
		inWindow := windowStart.IsZero() || entry.Timestamp.IsZero() || !entry.Timestamp.Before(windowStart)
		if inWindow {
			if sig, ok := matchBootSignatureLower(entry.Text, lower); ok {
				if seenBootSig == nil {
					seenBootSig = make(map[string]struct{})
				}
				if _, exists := seenBootSig[sig.name]; !exists {
					seenBootSig[sig.name] = struct{}{}
					sigOrder = append(sigOrder, sig.name)
				}

				if sig.bootGroup {
					withinWindow := !lastBootGroupTime.IsZero() &&
						!entry.Timestamp.IsZero() &&
						entry.Timestamp.Sub(lastBootGroupTime) <= cfg.BootEventCoalesce &&
						entry.Timestamp.Sub(lastBootGroupTime) >= 0
					if groupSeen == nil {
						groupSeen = make(map[string]struct{})
					}
					_, dupInGroup := groupSeen[sig.name]
					if withinWindow && !dupInGroup {
						groupSeen[sig.name] = struct{}{}
						if entry.Timestamp.After(bootRep.LastSeen) {
							bootRep.LastSeen = entry.Timestamp
						}
					} else {
						clear(groupSeen)
						groupSeen[sig.name] = struct{}{}
						lastBootGroupTime = entry.Timestamp
						bootRep.EventCount++
						if !entry.Timestamp.IsZero() {
							if bootRep.FirstSeen.IsZero() || entry.Timestamp.Before(bootRep.FirstSeen) {
								bootRep.FirstSeen = entry.Timestamp
							}
							if entry.Timestamp.After(bootRep.LastSeen) {
								bootRep.LastSeen = entry.Timestamp
							}
						}
					}
				} else {
					if groupSeen != nil {
						clear(groupSeen)
					}
					lastBootGroupTime = time.Time{}
					bootRep.EventCount++
					if !entry.Timestamp.IsZero() {
						if bootRep.FirstSeen.IsZero() || entry.Timestamp.Before(bootRep.FirstSeen) {
							bootRep.FirstSeen = entry.Timestamp
						}
						if entry.Timestamp.After(bootRep.LastSeen) {
							bootRep.LastSeen = entry.Timestamp
						}
					}
				}
			}
		}

		// Crash-marker check (all retained entries).
		if strings.Contains(lower, "guru meditation error") {
			addCrash("guru_meditation", entry.Seq)
		}
		if strings.Contains(lower, "backtrace:") {
			addCrash("backtrace", entry.Seq)
		}
		if strings.Contains(lower, "abort() was called") || strings.Contains(lower, "panic handler") {
			addCrash("panic", entry.Seq)
		}
		if strings.Contains(lower, "exception") && exceptionRegex.MatchString(entry.Text) {
			addCrash("esp8266_exception", entry.Seq)
		}
		if strings.Contains(lower, "task watchdog got triggered") {
			addCrash("task_wdt", entry.Seq)
		}
		if strings.Contains(lower, "interrupt wdt timeout") {
			addCrash("int_wdt", entry.Seq)
		}
		if strings.Contains(lower, "brownout detector was triggered") {
			addCrash("brownout", entry.Seq)
		}
		if strings.Contains(lower, "stack smashing protect failure") {
			addCrash("stack_canary", entry.Seq)
		}
		if strings.Contains(lower, "corrupt heap") {
			addCrash("heap_corrupt", entry.Seq)
		}
	}

	bootRep.Signatures = sigOrder
	if bootRep.EventCount >= cfg.BootLoopThreshold {
		bootRep.Detected = true
		bootRep.Summary = fmt.Sprintf("detected %d reset/boot events within %s (%s)", bootRep.EventCount, cfg.BootLoopWindow, strings.Join(sigOrder, ", "))
	}
	if crashRep.Detected {
		crashRep.Recommendation = "Run crash_decode using this port's buffered serial log (or raw crash_log) and a fresh .elf artifact."
	}
	return bootRep, crashRep
}

func analyzeWrongBaud(cfg HeuristicsConfig, input AnalysisInput) WrongBaudReport {
	rep := WrongBaudReport{
		ConfiguredBaud: input.ConfiguredBaud,
	}
	if len(input.RawTail) == 0 {
		return rep
	}

	raw := input.RawTail
	// If the rolling raw-byte ring has wrapped, skip up to 3 leading UTF-8 continuation bytes
	// caused by slicing mid-rune at the ring boundary.
	if input.RawTailWrapped {
		skipped := 0
		for len(raw) > 0 && skipped < 3 && (raw[0]&0xC0) == 0x80 {
			raw = raw[1:]
			skipped++
		}
	}

	cleaned := raw
	if bytes.IndexByte(raw, 0x1b) >= 0 {
		cleaned = ansiCSIRegex.ReplaceAll(raw, nil)
	}
	sample := 0
	bad := 0

	for i := 0; i < len(cleaned); {
		b := cleaned[i]
		// Allow ASCII printable and standard whitespace controls.
		if b == '\t' || b == '\n' || b == '\r' || (b >= 0x20 && b <= 0x7e) {
			sample++
			i++
			continue
		}
		// ASCII control bytes (other than \t, \r, \n) and DEL.
		if b < 0x20 || b == 0x7f {
			sample++
			bad++
			i++
			continue
		}
		// Multi-byte UTF-8 handling: tolerate an incomplete trailing rune (up to 3 bytes).
		if !utf8.FullRune(cleaned[i:]) && len(cleaned)-i <= 3 {
			break
		}
		r, size := utf8.DecodeRune(cleaned[i:])
		if r == utf8.RuneError && size == 1 {
			sample++
			bad++
			i++
			continue
		}
		sample += size
		if r >= 0x80 && r <= 0x9f {
			bad += size
		}
		i += size
	}

	rep.SampleBytes = sample
	rep.BadBytes = bad
	if sample > 0 {
		rep.BadRatio = float64(bad) / float64(sample)
	}
	if sample >= cfg.WrongBaudMinBytes && rep.BadRatio > cfg.WrongBaudBadRatio {
		rep.Detected = true
		for _, baud := range commonBaudRates {
			if baud != input.ConfiguredBaud {
				rep.SuggestedBauds = append(rep.SuggestedBauds, baud)
			}
		}
		rep.Summary = fmt.Sprintf(
			"%.1f%% invalid/non-printable bytes across %d raw bytes; likely baud-rate mismatch (configured: %d)",
			rep.BadRatio*100, sample, input.ConfiguredBaud,
		)
	}
	return rep
}

func analyzeSilence(cfg HeuristicsConfig, input AnalysisInput) SilenceReport {
	rep := SilenceReport{
		Threshold: cfg.SilenceThreshold,
	}
	if input.PortState != domain.PortStateMonitoring || input.Now.IsZero() {
		return rep
	}

	baseline := input.MonitorStartedAt
	if input.LastByteAt.After(baseline) {
		baseline = input.LastByteAt
	}
	if baseline.IsZero() {
		return rep
	}

	silent := input.Now.Sub(baseline)
	if silent < 0 {
		silent = 0
	}
	rep.SilentDuration = silent
	if silent >= cfg.SilenceThreshold {
		rep.Detected = true
		rep.ProbableCauses = []string{
			"Firmware does not initialize Serial output (missing Serial.begin) or is not currently logging.",
			"Configured baud rate does not match the firmware Serial.begin rate.",
			"Board is held in reset/bootloader mode or powered via a charge-only USB cable.",
			"For native USB-CDC boards (e.g., ESP32-S3/C3), USB CDC On Boot may be disabled in the FQBN options.",
		}
		rep.NextSteps = []string{
			"Verify Serial.begin(...) baud rate matches the monitor configuration.",
			"Press the board EN/RESET button to observe boot-ROM output (try 74880 baud for ESP8266).",
			"Confirm the USB cable supports data and check TX/RX wiring if using an external USB-UART bridge.",
			"For ESP32-S3/C3/C6 native USB, verify the CDC-on-boot board option is enabled and rebuild/reflash.",
		}
	}
	return rep
}
