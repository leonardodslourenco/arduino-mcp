package crash

import (
	"strconv"
	"strings"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

func parseXtensa(lines []string, p *ParsedCrash) {
	hasRegisters := false
	hasBacktrace := false
	var abortPC string
	var btAddrs []string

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

		if m := abortPCRegex.FindStringSubmatch(trimmed); len(m) >= 2 {
			if val, norm, ok := normalizeHexAddr(m[1]); ok && !isIgnoredSentinelAddr(val) {
				abortPC = norm
			}
			if len(m) >= 3 && m[2] != "" && p.CoreID == nil {
				if core, err := strconv.Atoi(m[2]); err == nil {
					p.CoreID = intPtr(core)
				}
			}
		}

		if pairs := regPairRegex.FindAllStringSubmatch(trimmed, -1); len(pairs) > 0 {
			for _, pair := range pairs {
				regName := pair[1]
				if _, norm, ok := normalizeHexAddr(pair[2]); ok {
					if p.Registers == nil {
						p.Registers = make(map[string]string)
					}
					p.Registers[regName] = norm
					hasRegisters = true
					switch regName {
					case "PC":
						p.PC = norm
					case "EXCVADDR":
						p.FaultAddr = norm
					}
				}
			}
			if hasXtensaReg(p.Registers) && p.Arch == domain.ArchUnknown {
				p.Arch = domain.ArchESP32Xtensa
			}
		}

		if m := backtraceRe.FindStringSubmatch(trimmed); len(m) == 2 {
			hasBacktrace = true
			if p.Arch == domain.ArchUnknown {
				p.Arch = domain.ArchESP32Xtensa
			}
			body := m[1]
			if strings.Contains(body, "|<-CORRUPTED") {
				p.CorruptedBacktrace = true
				p.ParseStatus = ParseStatusPartial
				p.addWarning("Backtrace is marked |<-CORRUPTED; frames past the corruption point may be missing or unreliable.")
			}
			if strings.Contains(body, "|<-CONTINUES") {
				p.ParseStatus = ParseStatusPartial
				p.addWarning("Backtrace is marked |<-CONTINUES; dump appears truncated before completion.")
			}
			for _, bp := range btPairRegex.FindAllStringSubmatch(body, -1) {
				if val, norm, ok := normalizeHexAddr(bp[1]); ok && !isIgnoredSentinelAddr(val) {
					btAddrs = append(btAddrs, norm)
				}
			}
		}
	}

	if p.PC == "" && abortPC != "" {
		p.PC = abortPC
	}

	if len(btAddrs) > 0 {
		p.Addresses = btAddrs
		p.AddressSource = AddressSourceBacktrace
		return
	}

	if hasRegisters || hasBacktrace || abortPC != "" {
		if p.PC != "" {
			if val, norm, ok := normalizeHexAddr(p.PC); ok && !isIgnoredSentinelAddr(val) {
				p.Addresses = []string{norm}
				p.AddressSource = AddressSourceRegisters
			}
		}
		if hasBacktrace {
			p.ParseStatus = ParseStatusPartial
			p.addWarning("Backtrace contained no valid code addresses; fell back to register PC if available.")
		} else if p.Type == CrashTypeGuruMeditation || p.Type == CrashTypeInterruptWDT || hasRegisters {
			p.ParseStatus = ParseStatusPartial
			p.addWarning("Crash dump is missing a Backtrace line; fell back to register PC if available.")
		}
	}
}

func hasXtensaReg(regs map[string]string) bool {
	if regs == nil {
		return false
	}
	for k := range regs {
		if k == "EXCVADDR" || k == "EXCCAUSE" || k == "PS" || strings.HasPrefix(k, "A") {
			return true
		}
	}
	return false
}
