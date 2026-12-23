---
name: arduino-triage
description: Run systematic end-to-end Arduino build, upload, Flash/RAM memory, and serial environment triage using arduino-doctor-mcp tools.
---

# Arduino Triage Workflow

Follow this sequence when investigating build failures, unexpected board behavior, or memory pressure:

1. **Environment Check:** Call `doctor_environment_check` first to verify `arduino-cli` version, `data_dir`, confined workspace root, extra build roots, active serial sessions, and discovered `addr2line` toolchains.
2. **Board & Port Discovery:** Call `board_list` to enumerate connected boards/ports and inspect which ports already have active monitor sessions (`monitoring`, `releasing`, `uploading`).
3. **Compile & Measure:** Call `sketch_compile` with `sketch_path` and `fqbn`. Review:
   - Compiler diagnostics (`compiler_err`, `compiler_out`).
   - Recorded manifest freshness anchor (`manifest`).
   - Flash/RAM utilization, threshold status (`ok`, `warn`, `critical`), and build-to-build deltas (`memory`).
4. **Flash Safely:** Call `sketch_upload` instead of asking the user to manually close the MCP serial monitor. The coordinator automatically transitions `monitoring -> releasing -> uploading -> monitoring` and handles USB-CDC port re-enumeration.
5. **Memory Follow-up:** Use `memory_report` to inspect cached `.arduino-doctor-memory.json` snapshots or pass `compile: true` to measure a rebuild.
6. **Runtime Verification:** Start or read serial logs with `serial_monitor_start` and `serial_monitor_read`, then run `serial_diagnose`. If crash markers appear, switch to the `esp-crash-decode` skill.
