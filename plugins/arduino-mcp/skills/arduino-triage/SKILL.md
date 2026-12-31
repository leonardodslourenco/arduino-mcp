---
name: arduino-triage
description: Run systematic end-to-end Arduino build, upload, Flash/RAM memory, package management, Workbench UI, and serial environment triage using arduino-mcp tools.
---

# Arduino Triage Workflow

Follow this sequence when investigating build failures, unexpected board behavior, or memory pressure:

1. **Interactive Overview (Optional):** On MCP Apps-capable hosts, call `open_workbench` to launch the Embedded Arduino Workbench UI (`ui://arduino-mcp/workbench.html`) with live environment status, ports, memory deltas, serial logs, and decoded crash frames. On text-only clients, proceed directly with the structured tools below.
2. **Environment Check:** Call `doctor_environment_check` first to verify `arduino-cli` version, `data_dir`, confined workspace root, extra build roots, active serial sessions, and discovered `addr2line` toolchains.
3. **Board, Core & Library Discovery:**
   - Call `board_list` to enumerate connected boards/ports and inspect active monitor session states (`monitoring`, `releasing`, `uploading`).
   - Use `board_listall` and `board_details` to resolve exact FQBNs and board options before compiling.
   - Use `core_list` / `core_install` and `lib_list` / `lib_search` / `lib_install` to check and safely install missing official cores or libraries (keep `update_index: false` unless needed).
4. **Compile & Measure:** Call `sketch_compile` with `sketch_path` and `fqbn`. Review:
   - Compiler diagnostics (`compiler_err`, `compiler_out`).
   - Recorded manifest freshness anchor (`manifest`).
   - Flash/RAM utilization, threshold status (`ok`, `warn`, `critical`), and build-to-build deltas (`memory`).
5. **Flash Safely (One-Shot Upload):** Call `sketch_upload` instead of asking the user to manually close the MCP serial monitor. The coordinator automatically transitions `monitoring -> releasing -> uploading -> monitoring` and handles USB-CDC port re-enumeration.
   - Use `compile_first: true` to compile and flash in a single call.
   - Use `wait_boot_ms` to capture initial post-upload boot logs immediately after flashing.
6. **Memory Follow-up:** Use `memory_report` to inspect cached `.arduino-mcp-memory.json` snapshots or pass `compile: true` to measure a rebuild.
7. **Runtime Verification & Interaction:** Start or read serial logs with `serial_monitor_start` and `serial_monitor_read`, send AT/debug commands via `serial_monitor_write`, trigger controlled resets with `serial_monitor_reset`, and run `serial_diagnose`. If crash markers appear, switch to the `esp-crash-decode` skill.
