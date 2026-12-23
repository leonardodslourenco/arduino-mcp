package crash

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

var (
	ansiCSIRegex  = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	espROMRegex   = regexp.MustCompile(`(?i)\bESP-ROM:(esp32(?:s2|s3|c2|c3|c5|c6|h2|p4)?)`)
	etsBootRegex  = regexp.MustCompile(`^ets\s+[A-Za-z]{3}\s+\d+`)
	rstBootRegex  = regexp.MustCompile(`^rst:0x[0-9a-fA-F]+`)
	guruHeaderRe  = regexp.MustCompile(`Guru Meditation Error:\s*Core\s+(\d+)\s+panic'ed\s*\(([^)]+)\)`)
	coreDumpHdrRe = regexp.MustCompile(`Core\s+(\d+)\s+register dump:`)
	abortPCRegex  = regexp.MustCompile(`abort\(\)\s+was called at PC\s+(0x[0-9a-fA-F]+)(?:\s+on core\s+(\d+))?`)
	regPairRegex  = regexp.MustCompile(`\b(PC|PS|EXCVADDR|EXCCAUSE|MEPC|RA|SP|GP|TP|MCAUSE|MTVAL|A(?:1[0-5]|[0-9]))\s*:\s*(0x[0-9a-fA-F]+)`)
	backtraceRe   = regexp.MustCompile(`Backtrace:\s*(.*)$`)
	btPairRegex   = regexp.MustCompile(`(0x[0-9a-fA-F]+):(0x[0-9a-fA-F]+)`)
	chipTokenRe   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(esp32(?:[-_]?)(s2|s3|c2|c3|c5|c6|h2|p4)|esp32|esp8266)(?:$|[^a-z0-9])`)
	shortChipRe   = regexp.MustCompile(`(?i)(?:^|[_-])(s2|s3|c2|c3|c5|c6|h2|p4)(?:[_-]|$)`)
)

const maxExceptionFieldBytes = 1024

type crashBlock struct {
	startLine      int
	lines          []string
	hasHeapCorrupt bool
	hasIntWDT      bool
}

// Parse extracts structured crash metadata and deduplicated candidate addresses from
// the latest crash block found in rawLog.
func Parse(rawLog string, opts ParseOptions) (*ParsedCrash, error) {
	if strings.TrimSpace(rawLog) == "" {
		return nil, domain.NewError(
			domain.ErrValidation,
			"crash log must not be empty",
			"Provide serial output containing an ESP32 or ESP8266 crash dump.",
		)
	}

	var warnings []string
	text := rawLog
	if len(text) > MaxCrashLogBytes {
		text = text[len(text)-MaxCrashLogBytes:]
		for len(text) > 0 && !utf8.RuneStart(text[0]) {
			text = text[1:]
		}
		if idx := strings.IndexAny(text, "\r\n"); idx >= 0 && idx < len(text)-1 {
			text = text[idx+1:]
		}
		warnings = append(warnings, fmt.Sprintf("Crash log exceeded %d bytes; analyzed trailing window only.", MaxCrashLogBytes))
	}

	text = normalizeLog(text)
	lines := strings.Split(text, "\n")

	blocks := segmentCrashBlocks(lines)
	if len(blocks) == 0 {
		return nil, domain.NewError(
			domain.ErrCrashNotDetected,
			"no ESP32 or ESP8266 crash dump detected in log",
			"Verify that the log contains a panic, Guru Meditation Error, Exception, watchdog, or brownout banner.",
		)
	}

	if len(blocks) > 1 {
		warnings = append(warnings, fmt.Sprintf("Detected %d crash blocks in log; decoded the latest block only.", len(blocks)))
	}

	latest := blocks[len(blocks)-1]
	parsed := &ParsedCrash{
		Type:             CrashTypeUnknown,
		Arch:             domain.ArchUnknown,
		AddressSource:    AddressSourceNone,
		ParseStatus:      ParseStatusComplete,
		TotalCrashBlocks: len(blocks),
		Warnings:         warnings,
	}

	blockText := strings.Join(latest.lines, "\n")
	parsed.RawExcerpt = boundExcerpt(blockText, MaxRawExcerptBytes)
	if len(blockText) > MaxRawExcerptBytes {
		parsed.addWarning(fmt.Sprintf("Raw crash excerpt truncated to %d bytes.", MaxRawExcerptBytes))
	}

	// Infer baseline arch/chip hints from FQBN, explicit ChipHint, and ESP-ROM banners.
	fqbnArch, fqbnChip := InferArchAndChipFromFQBN(opts.FQBN)
	romChip := detectESPRomChip(lines, latest.startLine, len(latest.lines))
	parsed.ChipHint = normalizeChipHint(firstNonEmpty(opts.ChipHint, romChip, fqbnChip))
	if fqbnArch != domain.ArchUnknown {
		parsed.Arch = fqbnArch
	}

	// Dispatch watchdog/banner matchers first so compound crashes preserve root-cause Type.
	parseWatchdogAndBanners(latest.lines, parsed)

	// Dispatch syntax-specific parsers on the selected block.
	switch {
	case looksLikeESP8266Block(latest.lines):
		parseESP8266(latest.lines, parsed)
	case looksLikeRISCVBlock(latest.lines):
		parseRISCV(latest.lines, parsed)
	default:
		parseXtensa(latest.lines, parsed)
	}

	// Refine architecture from ChipHint if still unknown.
	if parsed.Arch == domain.ArchUnknown && parsed.ChipHint != "" {
		parsed.Arch = archFromChipHint(parsed.ChipHint)
	}

	// Cap and normalize candidate addresses and bounded diagnostic fields.
	parsed.ExceptionReason = boundExcerpt(parsed.ExceptionReason, maxExceptionFieldBytes)
	parsed.ExceptionDetail = boundExcerpt(parsed.ExceptionDetail, maxExceptionFieldBytes)
	parsed.Addresses = finalizeAddresses(parsed.Addresses, parsed)
	if len(parsed.Addresses) == 0 && parsed.AddressSource != AddressSourceNone {
		parsed.AddressSource = AddressSourceNone
	}

	return parsed, nil
}

// InferArchAndChipFromFQBN infers the target architecture and normalized chip hint from an FQBN.
func InferArchAndChipFromFQBN(fqbn string) (domain.Arch, string) {
	trimmed := strings.ToLower(strings.TrimSpace(fqbn))
	if trimmed == "" {
		return domain.ArchUnknown, ""
	}
	parts := strings.Split(trimmed, ":")
	if len(parts) < 3 {
		return domain.ArchUnknown, ""
	}
	archPart := parts[1]
	boardPart := parts[2]
	optPart := ""
	if len(parts) >= 4 {
		optPart = strings.Join(parts[3:], ":")
	}

	switch archPart {
	case "esp8266":
		return domain.ArchESP8266Xtensa, "esp8266"
	case "avr":
		return domain.ArchAVR, "avr"
	case "esp32":
		combined := boardPart
		if optPart != "" {
			combined += ":" + optPart
		}
		if chip := extractESP32Chip(combined); chip != "" {
			return archFromChipHint(chip), chip
		}
		return domain.ArchESP32Xtensa, "esp32"
	default:
		if strings.Contains(trimmed, "esp8266") {
			return domain.ArchESP8266Xtensa, "esp8266"
		}
		if chip := extractESP32Chip(trimmed); chip != "" {
			return archFromChipHint(chip), chip
		}
		return domain.ArchUnknown, ""
	}
}

func extractESP32Chip(s string) string {
	if m := chipTokenRe.FindStringSubmatch(s); len(m) >= 3 && m[2] != "" {
		return "esp32" + strings.ToLower(m[2])
	}
	if m := shortChipRe.FindStringSubmatch(s); len(m) >= 2 {
		return "esp32" + strings.ToLower(m[1])
	}
	if strings.Contains(s, "esp32") {
		return "esp32"
	}
	return ""
}

func archFromChipHint(chip string) domain.Arch {
	switch normalizeChipHint(chip) {
	case "esp32c2", "esp32c3", "esp32c5", "esp32c6", "esp32h2", "esp32p4":
		return domain.ArchESP32RISCV
	case "esp32", "esp32s2", "esp32s3":
		return domain.ArchESP32Xtensa
	case "esp8266":
		return domain.ArchESP8266Xtensa
	case "avr":
		return domain.ArchAVR
	default:
		return domain.ArchUnknown
	}
}

func normalizeChipHint(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, "_", "")
	return s
}

func normalizeLog(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if strings.ContainsRune(s, '\x1b') {
		s = ansiCSIRegex.ReplaceAllString(s, "")
	}
	return s
}

func segmentCrashBlocks(lines []string) []crashBlock {
	var blocks []crashBlock
	var current *crashBlock

	flush := func() {
		if current != nil && len(current.lines) > 0 {
			blocks = append(blocks, *current)
		}
		current = nil
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)

		// Include closing <<<stack<<< marker inside the active block, then flush.
		if current != nil && strings.Contains(trimmed, "<<<stack<<<") {
			current.lines = append(current.lines, line)
			flush()
			continue
		}

		if isBlockEndLine(trimmed) {
			if current != nil {
				flush()
			}
			continue
		}

		if isPrimaryCrashStart(trimmed) {
			// Avoid splitting a compound crash when secondary banners (e.g. assert failed after CORRUPT HEAP) appear.
			if current != nil && shouldMergeIntoCurrent(current, trimmed) {
				current.lines = append(current.lines, line)
				if !current.hasHeapCorrupt && heapCorruptRe.MatchString(trimmed) {
					current.hasHeapCorrupt = true
				}
				if !current.hasIntWDT && intWDTRe.MatchString(trimmed) {
					current.hasIntWDT = true
				}
				continue
			}
			if current != nil {
				flush()
			}
			current = &crashBlock{
				startLine:      i,
				lines:          []string{line},
				hasHeapCorrupt: strings.Contains(strings.ToUpper(trimmed), "CORRUPT HEAP:") && heapCorruptRe.MatchString(trimmed),
				hasIntWDT:      strings.Contains(strings.ToLower(trimmed), "interrupt wdt") && intWDTRe.MatchString(trimmed),
			}
			continue
		}

		if current == nil && isStandaloneCrashStart(trimmed) {
			current = &crashBlock{startLine: i, lines: []string{line}}
			continue
		}

		if current != nil {
			current.lines = append(current.lines, line)
			if !current.hasHeapCorrupt && strings.Contains(strings.ToUpper(trimmed), "CORRUPT HEAP:") && heapCorruptRe.MatchString(trimmed) {
				current.hasHeapCorrupt = true
			}
			if !current.hasIntWDT && strings.Contains(strings.ToLower(trimmed), "interrupt wdt") && intWDTRe.MatchString(trimmed) {
				current.hasIntWDT = true
			}
		}
	}
	flush()
	return blocks
}

func isPrimaryCrashStart(trimmed string) bool {
	if strings.Contains(trimmed, "Guru Meditation Error:") {
		return true
	}
	if strings.Contains(trimmed, "Exception") && esp8266ExcRe.MatchString(trimmed) {
		return true
	}
	return isWatchdogOrBannerStart(trimmed)
}

func shouldMergeIntoCurrent(current *crashBlock, trimmed string) bool {
	// CORRUPT HEAP: is often immediately followed by assert failed: in ESP-IDF.
	if current.hasHeapCorrupt && (assertFailedRe.MatchString(trimmed) || assertionQuotedRe.MatchString(trimmed)) {
		return true
	}
	// Guru Meditation Error carrying Interrupt wdt timeout after standalone Interrupt wdt banner.
	if current.hasIntWDT && guruHeaderRe.MatchString(trimmed) {
		return true
	}
	return false
}

func isStandaloneCrashStart(trimmed string) bool {
	return (strings.Contains(trimmed, "abort()") && abortPCRegex.MatchString(trimmed)) ||
		(strings.Contains(trimmed, "register dump:") && coreDumpHdrRe.MatchString(trimmed)) ||
		strings.Contains(trimmed, "Backtrace:") ||
		strings.Contains(trimmed, ">>>stack>>>")
}

func isBlockEndLine(trimmed string) bool {
	return strings.HasPrefix(trimmed, "Rebooting...") ||
		strings.HasPrefix(trimmed, "ESP-ROM:") ||
		(strings.HasPrefix(trimmed, "ets ") && etsBootRegex.MatchString(trimmed)) ||
		(strings.HasPrefix(trimmed, "rst:0x") && rstBootRegex.MatchString(trimmed))
}

func detectESPRomChip(lines []string, blockStart, blockLen int) string {
	end := blockStart + blockLen
	if end > len(lines) {
		end = len(lines)
	}
	// Prefer ESP-ROM marker inside or closest before the selected crash block.
	for i := end - 1; i >= 0; i-- {
		if m := espROMRegex.FindStringSubmatch(lines[i]); len(m) >= 2 {
			return strings.ToLower(m[1])
		}
	}
	// Fallback to any ESP-ROM marker after the selected block.
	for i := end; i < len(lines); i++ {
		if m := espROMRegex.FindStringSubmatch(lines[i]); len(m) >= 2 {
			return strings.ToLower(m[1])
		}
	}
	return ""
}

func (p *ParsedCrash) addWarning(msg string) {
	if msg == "" {
		return
	}
	for _, existing := range p.Warnings {
		if existing == msg {
			return
		}
	}
	p.Warnings = append(p.Warnings, msg)
}

func normalizeHexAddr(raw string) (uint32, string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "0x")
	s = strings.TrimPrefix(s, "0X")
	if s == "" || len(s) > 8 {
		return 0, "", false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, "", false
	}
	return uint32(v), fmt.Sprintf("0x%08x", uint32(v)), true
}

func isIgnoredSentinelAddr(addr uint32) bool {
	return addr == 0x00000000 || addr == 0xffffffff
}

func finalizeAddresses(raw []string, p *ParsedCrash) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, min(len(raw), MaxCandidateAddresses))
	truncated := false
	for _, candidate := range raw {
		val, norm, ok := normalizeHexAddr(candidate)
		if !ok || isIgnoredSentinelAddr(val) {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		if len(out) >= MaxCandidateAddresses {
			truncated = true
			break
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if truncated {
		p.addWarning(fmt.Sprintf("Candidate addresses truncated to maximum limit of %d.", MaxCandidateAddresses))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func boundExcerpt(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func intPtr(v int) *int {
	return &v
}
