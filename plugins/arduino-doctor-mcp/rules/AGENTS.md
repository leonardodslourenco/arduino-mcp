# Arduino Doctor MCP — Operational Rules

- **Non-destructive diagnostics:** Never automatically terminate external OS processes holding a COM or serial port. Report lock ownership (`PORT_ACCESS_DENIED` / `WinError 5`) and provide safe manual remediation steps.
- **Exclusive upload coordination:** Always perform firmware uploads through `sketch_upload` so the server's serial coordinator releases any active monitor handle cleanly before flashing and optionally resumes afterward.
- **ELF freshness discipline:** Never override `STALE_ELF` with `allow_stale_elf: true` silently. Prefer recompiling via `sketch_compile` first; only override when explicitly requested and clearly flag that symbolicated frames may not match the running binary.
- **Workspace confinement:** Keep sketches, build outputs, and ELF artifacts within the configured workspace (or explicitly authorized `ARDUINO_DOCTOR_EXTRA_BUILD_ROOTS`).
- **Stdio hygiene:** Do not ask users to pipe custom shell wrappers around `arduino-doctor-mcp`; it runs directly over MCP stdio with strict `stdout`/`stderr` isolation.
