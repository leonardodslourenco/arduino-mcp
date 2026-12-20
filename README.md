# arduino-doctor-mcp

A lightweight, high-performance **Go** MCP server, diagnostic engine, and **Google Antigravity plugin** for `arduino-cli` and embedded firmware development (Arduino AVR, ESP32/ESP8266 Xtensa & RISC-V).

Built using the [`workflow-staff`](../workflow-staff) multi-agent engineering workflow (Chief of Staff + `staff-architect`, `staff-engineer`, `qa-verifier`, and `code-auditor`).

## Planned Capabilities (4-Milestone MVP)

1. **Safe `arduino-cli` Adapter & Fresh `.elf` Resolver:** Direct `exec.CommandContext` execution (zero shell interpolation), strict FQBN/port/path validation, workspace confinement, and `.elf` freshness verification to prevent decoding stale symbols.
2. **ESP32 / ESP8266 Crash & Backtrace Decoder:** Parses Guru Meditation errors, panics, and watchdog resets, locates the matching Xtensa or RISC-V `addr2line` binary under `Arduino15/packages/...`, and maps raw addresses to exact `file:line` frames.
3. **Serial Session State Machine & Diagnostics:** Exclusive serial port ownership (`closed → monitoring → releasing → uploading → monitoring`), fixed-memory ring buffer (immune to infinite serial floods), heuristics for boot loops, wrong baud rate, and serial silence, plus clean Windows `COM` access-denied error handling.
4. **MCP Server (`stdio`) + Flash/RAM Report + Antigravity Plugin Bundle:** Strict `stdout` isolation for JSON-RPC, Flash/RAM budget breakdown, and an installable Antigravity plugin (`plugin.json`, `mcp_config.json`, skills).

## Prerequisites

- **Go `1.24+`** (recommended: latest Go `1.27.x` — zero CGO required on Windows)
- **Optional (for physical hardware testing):** `arduino-cli` on `PATH` (all unit and integration tests run deterministically with mock runners and real crash/serial fixtures without a board connected)

## Status

Repository initialized from `workflow-staff`. Next step: open this directory in **Google Antigravity** and run `spec-planner` to generate and approve `SPEC_CHECKLIST.md` before Milestone 1.
