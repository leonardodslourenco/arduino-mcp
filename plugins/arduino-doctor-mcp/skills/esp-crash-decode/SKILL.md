---
name: esp-crash-decode
description: Parse and symbolicate ESP32 (Xtensa/RISC-V) and ESP8266 crash dumps, watchdogs, and backtraces safely with ELF freshness verification.
---

# ESP32 / ESP8266 Crash Decode Workflow

Use this workflow whenever serial logs show `Guru Meditation Error`, `Exception (0..29)`, `Backtrace:`, `Task watchdog got triggered`, `Interrupt wdt timeout`, `Brownout`, or heap/assert panics.

1. **Confirm Crash Markers:** If a port is actively monitored, call `serial_diagnose` or `serial_monitor_read` to confirm crash signatures.
2. **Decode Against a Fresh ELF:** Call `crash_decode` with:
   - `sketch_path`: workspace-confined sketch directory.
   - Either `crash_log` (raw pasted dump) **or** `port` (pulls directly from the monitored ring buffer).
   - Optional `fqbn`, `chip_hint`, `build_path`, or `elf_path` if using an authorized extra build root.
3. **Respect the Stale-ELF Guard:**
   - If `crash_decode` returns `STALE_ELF` (`stale_sources_modified`, `stale_elf_mismatch`, or `stale_fqbn_mismatch`), **recompile first** via `sketch_compile` so line numbers match the running firmware.
   - Only pass `allow_stale_elf: true` when the user explicitly confirms they want best-effort decoding against an older binary, and clearly highlight the warning in your summary.
4. **Report Root Cause:** Present the crash type, exception reason, core/fault address (`PC`/`EXCVADDR`/`MEPC`), starving tasks (if Task WDT), and the highest-signal symbolicated frames (file, line, function, inlined markers).
5. **Toolchain Missing:** If `TOOLCHAIN_NOT_FOUND` occurs, advise installing the matching core via `arduino-cli core install esp32:esp32` or `arduino-cli core install esp8266:esp8266`.
