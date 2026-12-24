package crash

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

type addrRange struct {
	start uint32
	end   uint32 // exclusive
}

var (
	riscvStackLineRe = regexp.MustCompile(`^(?:0x)?[0-9a-fA-F]{4,8}:\s*(.*)$`)
	hexWordRe        = regexp.MustCompile(`\b(?:0[xX])?([0-9a-fA-F]{8})\b`)
	partialHexRe     = regexp.MustCompile(`(?:^|\s)0[xX][0-9a-fA-F]{0,7}$`)

	riscvCauseTable = map[uint32]string{
		0:  "Instruction address misaligned",
		1:  "Instruction access fault",
		2:  "Illegal instruction",
		3:  "Breakpoint",
		4:  "Load address misaligned",
		5:  "Load access fault",
		6:  "Store/AMO address misaligned",
		7:  "Store/AMO access fault",
		8:  "Environment call from U-mode",
		9:  "Environment call from S-mode",
		11: "Environment call from M-mode",
		12: "Instruction page fault",
		13: "Load page fault",
		15: "Store/AMO page fault",
	}

	riscvRangesByChip = map[string][]addrRange{
		"esp32c3": {
			{0x40000000, 0x40060000},
			{0x4037c000, 0x403e0000},
			{0x42000000, 0x43000000},
		},
		"esp32c6": {
			{0x40000000, 0x40050000},
			{0x40800000, 0x40880000},
			{0x42000000, 0x43000000},
		},
		"esp32h2": {
			{0x40000000, 0x40020000},
			{0x40800000, 0x40850000},
			{0x42000000, 0x42800000},
		},
		"esp32p4": {
			{0x40000000, 0x44000000},
			{0x48000000, 0x4c000000},
			{0x4fc00000, 0x4fc20000},
			{0x4ff00000, 0x4ffc0000},
		},
	}

	riscvRangesUnion = []addrRange{
		{0x40000000, 0x40060000},
		{0x4037c000, 0x403e0000},
		{0x40800000, 0x40880000},
		{0x42000000, 0x44000000},
		{0x4fc00000, 0x4fc20000},
		{0x4ff00000, 0x4ffc0000},
	}
)

func looksLikeRISCVBlock(lines []string) bool {
	for _, line := range lines {
		if strings.Contains(line, "MEPC") ||
			strings.Contains(line, "MCAUSE") ||
			strings.Contains(line, "MTVAL") ||
			strings.Contains(line, "Stack memory:") {
			return true
		}
	}
	return false
}

func parseRISCV(lines []string, p *ParsedCrash) {
	if p.Arch == domain.ArchUnknown {
		p.Arch = domain.ArchESP32RISCV
	}

	inStack := false
	hasStackHeader := false
	hasStackWords := false
	hasRegisters := false
	stackTruncated := false

	var stackAddrs []string
	ranges, ok := riscvRangesByChip[normalizeChipHint(p.ChipHint)]
	if !ok {
		ranges = riscvRangesUnion
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		if m := guruHeaderRe.FindStringSubmatch(trimmed); len(m) == 3 {
			if core, err := strconv.Atoi(m[1]); err == nil {
				p.CoreID = intPtr(core)
			}
			reason := strings.TrimSpace(m[2])
			p.ExceptionReason = reason
			if strings.Contains(strings.ToLower(reason), "interrupt wdt timeout") {
				p.Type = CrashTypeInterruptWDT
			} else if p.Type == CrashTypeUnknown {
				p.Type = CrashTypeGuruMeditation
			}
		}

		if m := coreDumpHdrRe.FindStringSubmatch(trimmed); len(m) >= 2 && p.CoreID == nil {
			if core, err := strconv.Atoi(m[1]); err == nil {
				p.CoreID = intPtr(core)
			}
		}

		if strings.HasPrefix(trimmed, "Stack memory:") {
			inStack = true
			hasStackHeader = true
			continue
		}

		if inStack {
			if trimmed == "" || strings.HasPrefix(trimmed, "ELF file SHA256:") {
				inStack = false
				continue
			}
			m := riscvStackLineRe.FindStringSubmatch(trimmed)
			if len(m) != 2 {
				inStack = false
				continue
			}
			// Strictly inspect only tokens AFTER "<offset>:".
			afterColon := strings.TrimSpace(m[1])
			if afterColon == "" || partialHexRe.MatchString(afterColon) {
				stackTruncated = true
			}
			for _, wm := range hexWordRe.FindAllStringSubmatch(afterColon, -1) {
				val, norm, ok := normalizeHexAddr(wm[1])
				if !ok || isIgnoredSentinelAddr(val) {
					continue
				}
				hasStackWords = true
				if isRISCVExecAddrInRanges(val, ranges) {
					stackAddrs = append(stackAddrs, norm)
				}
			}
			continue
		}

		if pairs := regPairRegex.FindAllStringSubmatch(trimmed, -1); len(pairs) > 0 {
			for _, pair := range pairs {
				regName := pair[1]
				if val, norm, ok := normalizeHexAddr(pair[2]); ok {
					if p.Registers == nil {
						p.Registers = make(map[string]string)
					}
					p.Registers[regName] = norm
					hasRegisters = true
					switch regName {
					case "MEPC":
						p.PC = norm
					case "MTVAL":
						p.FaultAddr = norm
					case "MCAUSE":
						// Keep numeric exception code and fallback description when header is absent/unknown.
						if cause, found := riscvCauseTable[val&0x7fffffff]; found && val&0x80000000 == 0 {
							if p.ExceptionDetail == "" {
								p.ExceptionDetail = cause
							}
							if p.ExceptionReason == "" {
								p.ExceptionReason = cause
							}
						}
					}
				}
			}
		}
	}

	var candidates []string
	if mepc, ok := p.Registers["MEPC"]; ok {
		if val, norm, valid := normalizeHexAddr(mepc); valid && !isIgnoredSentinelAddr(val) && isRISCVExecAddrInRanges(val, ranges) {
			candidates = append(candidates, norm)
		}
	}
	if ra, ok := p.Registers["RA"]; ok {
		if val, norm, valid := normalizeHexAddr(ra); valid && !isIgnoredSentinelAddr(val) && isRISCVExecAddrInRanges(val, ranges) {
			candidates = append(candidates, norm)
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

	if hasRegisters && (!hasStackHeader || !hasStackWords) {
		p.ParseStatus = ParseStatusPartial
		p.addWarning("RISC-V crash dump is missing Stack memory data; only register candidates were extracted.")
	} else if stackTruncated {
		p.ParseStatus = ParseStatusPartial
		p.addWarning("RISC-V Stack memory dump appears truncated; candidate list may be incomplete.")
	}
}

func isRISCVExecAddrInRanges(addr uint32, ranges []addrRange) bool {
	// RV32IMC compressed instructions are 2-byte aligned; never enforce 4-byte alignment.
	if addr&1 != 0 {
		return false
	}
	return inAnyAddrRange(addr, ranges)
}

func inAnyAddrRange(addr uint32, ranges []addrRange) bool {
	for _, r := range ranges {
		if addr >= r.start && addr < r.end {
			return true
		}
	}
	return false
}
