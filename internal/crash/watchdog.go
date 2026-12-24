package crash

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const maxStarvingTasks = 64

var (
	taskWDTStartRe      = regexp.MustCompile(`(?i)Task watchdog got triggered`)
	taskWDTDidNotReset  = regexp.MustCompile(`(?i)did not reset the watchdog in time`)
	taskWDTTaskBulletRe = regexp.MustCompile(`(?:^|[\s:])-\s*([A-Za-z0-9_.-]+)(?:\s*\(CPU[^)]*\))?`)
	intWDTRe            = regexp.MustCompile(`(?i)Interrupt wdt timeout on CPU\s*(\d+)`)
	brownoutRe          = regexp.MustCompile(`(?i)Brownout detector was triggered`)
	heapCorruptRe       = regexp.MustCompile(`(?i)CORRUPT HEAP:\s*(.*)`)
	assertFailedRe      = regexp.MustCompile(`(?i)assert failed:\s*(.*)`)
	assertionQuotedRe   = regexp.MustCompile(`(?i)assertion\s+"[^"]+"\s+failed:\s*(.*)`)
	esp8266SoftWDTRe    = regexp.MustCompile(`(?i)\bSoft WDT reset\b`)
	esp8266HWWDTRe      = regexp.MustCompile(`(?i)\bwdt reset\b`)
)

func isESP8266HWWDTLine(trimmed string) bool {
	if esp8266SoftWDTRe.MatchString(trimmed) {
		return false
	}
	return esp8266HWWDTRe.MatchString(trimmed)
}

func isWatchdogOrBannerStart(trimmed string) bool {
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "task watchdog got triggered") {
		return true
	}
	if strings.Contains(lower, "interrupt wdt timeout") && intWDTRe.MatchString(trimmed) {
		return true
	}
	if strings.Contains(lower, "brownout detector was triggered") {
		return true
	}
	if strings.Contains(lower, "corrupt heap:") && heapCorruptRe.MatchString(trimmed) {
		return true
	}
	if strings.Contains(lower, "assert failed:") && assertFailedRe.MatchString(trimmed) {
		return true
	}
	if strings.Contains(lower, "assertion ") && assertionQuotedRe.MatchString(trimmed) {
		return true
	}
	if strings.Contains(lower, "wdt reset") {
		return esp8266SoftWDTRe.MatchString(trimmed) || esp8266HWWDTRe.MatchString(trimmed)
	}
	return false
}

func parseWatchdogAndBanners(lines []string, p *ParsedCrash) {
	inStarvingSection := false
	starvingTasksTruncated := false
	var seenTasks map[string]struct{}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		// Task WDT banner + starving tasks list.
		if taskWDTStartRe.MatchString(trimmed) {
			if p.Type == CrashTypeUnknown {
				p.Type = CrashTypeTaskWDT
			}
			if taskWDTDidNotReset.MatchString(trimmed) {
				inStarvingSection = true
			}
			continue
		}
		if taskWDTDidNotReset.MatchString(trimmed) {
			inStarvingSection = true
			continue
		}
		if inStarvingSection {
			if strings.Contains(trimmed, "Tasks currently running:") || strings.Contains(trimmed, "Aborting.") {
				inStarvingSection = false
			} else if starvingTasksTruncated {
				continue
			} else if m := taskWDTTaskBulletRe.FindStringSubmatch(trimmed); len(m) == 2 {
				task := m[1]
				if seenTasks == nil {
					seenTasks = make(map[string]struct{})
				}
				if _, dup := seenTasks[task]; dup {
					continue
				}
				if len(p.StarvingTasks) >= maxStarvingTasks {
					starvingTasksTruncated = true
					continue
				}
				seenTasks[task] = struct{}{}
				p.StarvingTasks = append(p.StarvingTasks, task)
				continue
			}
		}

		// Interrupt WDT.
		if m := intWDTRe.FindStringSubmatch(trimmed); len(m) == 2 {
			p.Type = CrashTypeInterruptWDT
			if p.CoreID == nil {
				if core, err := strconv.Atoi(m[1]); err == nil {
					p.CoreID = intPtr(core)
				}
			}
			if p.ExceptionReason == "" {
				p.ExceptionReason = m[0]
			}
			continue
		}

		// Brownout.
		if brownoutRe.MatchString(trimmed) {
			if p.Type == CrashTypeUnknown {
				p.Type = CrashTypeBrownout
			}
			if p.ExceptionReason == "" {
				p.ExceptionReason = "Brownout detector was triggered"
			}
			continue
		}

		// Heap corruption.
		if m := heapCorruptRe.FindStringSubmatch(trimmed); len(m) == 2 {
			if p.Type == CrashTypeUnknown {
				p.Type = CrashTypeHeapCorruption
			}
			if p.ExceptionDetail == "" {
				p.ExceptionDetail = strings.TrimSpace(m[1])
			}
			continue
		}

		// Assert failed.
		if m := assertFailedRe.FindStringSubmatch(trimmed); len(m) == 2 {
			if p.Type == CrashTypeUnknown {
				p.Type = CrashTypeAssertFailed
			}
			if p.ExceptionDetail == "" {
				p.ExceptionDetail = strings.TrimSpace(m[1])
			}
			continue
		}
		if m := assertionQuotedRe.FindStringSubmatch(trimmed); len(m) == 2 {
			if p.Type == CrashTypeUnknown {
				p.Type = CrashTypeAssertFailed
			}
			if p.ExceptionDetail == "" {
				p.ExceptionDetail = strings.TrimSpace(m[1])
			}
			continue
		}

		// ESP8266 Soft WDT.
		if esp8266SoftWDTRe.MatchString(trimmed) {
			if p.Type == CrashTypeUnknown {
				p.Type = CrashTypeESP8266SoftWDT
			}
			if p.ExceptionReason == "" {
				p.ExceptionReason = "Soft WDT reset"
			}
			continue
		}

		// ESP8266 HW WDT (excluding Soft WDT).
		if isESP8266HWWDTLine(trimmed) {
			if p.Type == CrashTypeUnknown {
				p.Type = CrashTypeESP8266HWWDT
			}
			if p.ExceptionReason == "" {
				p.ExceptionReason = "wdt reset"
			}
			continue
		}
	}

	if starvingTasksTruncated {
		p.addWarning(fmt.Sprintf("Task WDT starving tasks list truncated to maximum limit of %d.", maxStarvingTasks))
	}
}
