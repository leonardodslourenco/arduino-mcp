---
name: serial-port-recovery
description: Recover from Windows WinError 5 / Access is denied, busy ports, boot loops, wrong baud rates, and silent serial monitors without terminating external processes.
---

# Serial Port Recovery Workflow

Use this workflow when serial monitoring or firmware upload fails with `PORT_ACCESS_DENIED`, `PORT_BUSY_IN_STATE`, garbled output, repeated resets, or silence.

1. **Inspect Ownership First:** Call `board_list` and `serial_diagnose` for the target port to check the MCP coordinator state (`closed`, `monitoring`, `releasing`, `uploading`) and heuristic reports.
2. **Coordinate One-Shot Uploads:** Always use `sketch_upload` (with `resume_monitor: true` by default; optionally `compile_first: true` and `wait_boot_ms`) so the server releases its own handle cleanly before flashing and captures initial boot output. Never attempt concurrent `serial_monitor_start` / `serial_monitor_stop` while a port is `releasing` or `uploading`.
3. **Handle `PORT_ACCESS_DENIED` (`WinError 5` / `EACCES` / `EBUSY`) Non-Destructively:**
   - **Never** automatically kill external OS processes.
   - Guide the user to close competing monitors (Arduino IDE Serial Monitor, PlatformIO, PuTTY, VS Code Serial Monitor, screen/minicom).
   - Provide read-only inspection hints (Device Manager / unplug-replug USB cable on Windows; `ls -l` / `dialout` group check on Linux).
4. **Interact & Reset Safely:**
   - Send interactive commands (AT/shell/menu prompts) via `serial_monitor_write`.
   - Use `serial_monitor_reset` to trigger controlled hardware resets (supports `esp32` reset sequence or explicit `dtr`/`rts` pulse control) without tearing down the session.
   - Use long-polling `serial_monitor_read` with `wait_ms` and/or `until_pattern` to wait deterministically for boot banners or command responses instead of busy-looping.
5. **Act on `serial_diagnose` Heuristics:**
   - **Boot loop:** Check power supply/brownout, flash mode, watchdog starvation, and inspect crash banners with `crash_decode`.
   - **Wrong baud rate:** Stop the monitor with `serial_monitor_stop` and restart with `serial_monitor_start` using a suggested baud rate (`74880` for ESP8266 ROM boot logs, `115200` standard, `9600`, `460800`, or `921600`).
   - **Serial silence:** Verify TX/RX wiring, `Serial.begin(...)` baud match, board reset button / DTR behavior, and USB-CDC `wait for Serial` loops.
6. **USB-CDC Re-enumeration:** If `sketch_upload` returns a different `updated_upload_port` or `resumed_port`, switch subsequent reads and diagnostics to that updated port.
