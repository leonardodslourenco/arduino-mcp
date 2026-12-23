package crash

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

var (
	esp8266ExcRe       = regexp.MustCompile(`Exception\s*\((\d+)\)\s*:?`)
	esp8266RegRe       = regexp.MustCompile(`\b(epc1|epc2|epc3|excvaddr|depc)\s*=\s*(0x[0-9a-fA-F]+)`)
	esp8266StackLineRe = regexp.MustCompile(`^(?:0x)?[0-9a-fA-F]{4,8}:\s*(.*)$`)

	esp8266ExecRanges = []addrRange{
		{0x40000000, 0x40010000},
		{0x40100000, 0x40110000},
		{0x40200000, 0x40300000},
	}

	esp8266ExceptionCauses = [30]string{
		0:  "IllegalInstruction",
		1:  "Syscall",
		2:  "InstructionFetchError",
		3:  "LoadStoreError",
		4:  "Level1Interrupt",
		5:  "Alloca",
		6:  "IntegerDivideByZero",
		7:  "Reserved",
		8:  "Privileged",
		9:  "LoadStoreAlignmentError",
		10: "Reserved",
		11: "Reserved",
		12: "InstrPIFDataError",
		13: "LoadStorePIFDataError",
		14: "InstrPIFAddrError",
		15: "LoadStorePIFAddrError",
		16: "InstrTLBMiss",
		17: "InstrTLBMultiHit",
		18: "InstrFetchPrivilege",
		19: "Reserved",
		20: "InstrFetchProhibited",
		21: "Reserved",
		22: "Reserved",
		23: "Reserved",
		24: "LoadStoreTLBMiss",
		25: "LoadStoreTLBMultiHit",
		26: "LoadStorePrivilege",
		27: "Reserved",
		28: "LoadProhibited",
		29: "StoreProhibited",
	}
)

func esp8266ExceptionCause(code int) string {
	if code >= 0 && code < len(esp8266ExceptionCauses) {
		return esp8266ExceptionCauses[code]
	}
	return "Unknown"
}

func looksLikeESP8266Block(lines []string) bool {
	for _, line := range lines {
		if esp8266ExcRe.MatchString(line) ||
			strings.Contains(line, "epc1=") ||
			strings.Contains(line, ">>>stack>>>") ||
			strings.Contains(line, "Soft WDT reset") ||
			isESP8266HWWDTLine(strings.TrimSpace(line)) {
			return true
		}
	}
	return false
}

func parseESP8266(lines []string, p *ParsedCrash) {
	if p.Arch == domain.ArchUnknown {
		p.Arch = domain.ArchESP8266Xtensa
	}
	if p.ChipHint == "" {
		p.ChipHint = "esp8266"
	}

	inStack := false
	sawStackStart := false
	sawStackEnd := false
	var stackAddrs []string

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		if m := esp8266ExcRe.FindStringSubmatch(trimmed); len(m) == 2 {
			if code, err := strconv.Atoi(m[1]); err == nil {
				p.ExceptionCode = intPtr(code)
				p.ExceptionReason = esp8266ExceptionCause(code)
				if p.Type == CrashTypeUnknown {
					p.Type = CrashTypeESP8266Exception
				}
			}
		}

		if pairs := esp8266RegRe.FindAllStringSubmatch(trimmed, -1); len(pairs) > 0 {
			for _, pair := range pairs {
				name := strings.ToLower(pair[1])
				if _, norm, ok := normalizeHexAddr(pair[2]); ok {
					if p.Registers == nil {
						p.Registers = make(map[string]string)
					}
					p.Registers[name] = norm
					switch name {
					case "epc1":
						p.PC = norm
					case "excvaddr":
						p.FaultAddr = norm
					}
				}
			}
		}

		if strings.Contains(trimmed, ">>>stack>>>") {
			inStack = true
			sawStackStart = true
			continue
		}
		if strings.Contains(trimmed, "<<<stack<<<") {
			inStack = false
			sawStackEnd = true
			continue
		}

		if inStack {
			lower := strings.ToLower(trimmed)
			if trimmed == "" || strings.HasPrefix(lower, "ctx:") || strings.HasPrefix(lower, "sp:") {
				continue
			}
			m := esp8266StackLineRe.FindStringSubmatch(trimmed)
			if len(m) != 2 {
				continue
			}
			// Strictly inspect only hex words AFTER "<offset>:".
			afterColon := strings.TrimSpace(m[1])
			for _, wm := range hexWordRe.FindAllStringSubmatch(afterColon, -1) {
				val, norm, ok := normalizeHexAddr(wm[1])
				if !ok || isIgnoredSentinelAddr(val) {
					continue
				}
				if inAnyAddrRange(val, esp8266ExecRanges) {
					stackAddrs = append(stackAddrs, norm)
				}
			}
		}
	}

	var candidates []string
	for _, key := range []string{"epc1", "epc2", "epc3"} {
		if raw, ok := p.Registers[key]; ok {
			if val, norm, valid := normalizeHexAddr(raw); valid && !isIgnoredSentinelAddr(val) && inAnyAddrRange(val, esp8266ExecRanges) {
				candidates = append(candidates, norm)
			}
		}
	}
	candidates = append(candidates, stackAddrs...)

	if len(stackAddrs) > 0 {
		p.Addresses = candidates
		p.AddressSource = AddressSourceStackScan
	} else if len(candidates) > 0 {
		p.Addresses = candidates
		p.AddressSource = AddressSourceRegisters
	}

	if sawStackStart && !sawStackEnd {
		p.ParseStatus = ParseStatusPartial
		p.addWarning("ESP8266 stack dump opened with >>>stack>>> without a closing <<<stack<<< marker.")
	}
}
