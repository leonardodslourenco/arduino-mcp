---
name: esp-crash-decode
description: Parse and symbolicate ESP32 (Xtensa/RISC-V) and ESP8266 crash dumps, watchdogs, and backtraces safely with ELF freshness verification and Workbench UI visualization.
---

# ESP32 / ESP8266 Crash Decode Workflow

Use this workflow whenever serial logs show `Guru Meditation Error`, `Exception (0..29)`, `Backtrace:`, `Task watchdog got triggered`, `Interrupt wdt timeout`, `Brownout`, or heap/assert panics.

1. **Confirm Crash Markers:** If a port is actively monitored, call `serial_diagnose` or `serial_monitor_read` to confirm crash signatures.
2. **Choose Parse-Only vs. Symbolicated Mode:** Call `crash_decode` with either `crash_log` (raw pasted dump) **or** `port` (pulls directly from the monitored ring buffer):
   - **Parse-only mode (no `sketch_path`):** Omit `sketch_path` to quickly extract crash type, exception reason, core/fault registers (`PC`/`EXCVADDR`/`MEPC`), raw stack addresses, and watchdog starving tasks even before an `.elf` or matching sketch is available.
   - **Symbolicated mode (with `sketch_path`):** Provide the workspace-confined `sketch_path` (plus optional `fqbn`, `chip_hint`, `build_path`, or `elf_path` under an authorized extra build root) to resolve addresses to source files, line numbers, functions, and inlined frames via `addr2line`.
3. **Inspect in the Workbench UI:** On MCP Apps-capable hosts, open the Embedded Arduino Workbench UI (`open_workbench`) or inspect the inline `crash_decode` view to explore workspace-linked stack frames alongside serial logs and memory deltas.
4. **Respect the Stale-ELF Guard:**
   - If `crash_decode` returns `STALE_ELF` (`stale_sources_modified`, `stale_elf_mismatch`, or `stale_fqbn_mismatch`), **recompile first** via `sketch_compile` so line numbers match the running firmware.
   - Only pass `allow_stale_elf: true` when the user explicitly confirms they want best-effort decoding against an older binary, and clearly highlight the warning in your summary.
5. **Report Root Cause:** Present the crash type, exception reason, core/fault address (`PC`/`EXCVADDR`/`MEPC`), starving tasks (if Task WDT), and the highest-signal symbolicated frames (file, line, function, inlined markers).
6. **Toolchain Missing:** If `TOOLCHAIN_NOT_FOUND` occurs, advise installing the matching core via `core_install` (e.g. `esp32:esp32` or `esp8266:esp8266`).
