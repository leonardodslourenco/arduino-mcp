# arduino-mcp

[![CI](https://github.com/leonardodslourenco/arduino-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/leonardodslourenco/arduino-mcp/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Platforms](https://img.shields.io/badge/Platforms-Windows%20%7C%20Linux%20%7C%20macOS-blue)](#quick-start)
[![M8ven Score](https://m8ven.ai/badge/mcp/leonardodslourenco-arduino-mcp-x92n82?v=352deb5876372b731440fbf24935d86d)](https://m8ven.ai/mcp/leonardodslourenco-arduino-mcp-x92n82?s=readme)

A lightweight, pure-Go (`CGO_ENABLED=0`) **Model Context Protocol (MCP) stdio server**, terminal diagnostics CLI, and **Antigravity plugin** for `arduino-cli` v1 (Arduino AVR, ESP32 Xtensa/RISC-V, and ESP8266).

Ships as a single native binary (**~9.3 MiB** stripped on `windows/amd64`) with zero shell interpolation, multi-root workspace confinement, automatic `arduino-cli` discovery, transparent `fqbn`/`port` inference, exclusive bidirectional serial ownership, crash backtrace symbolication (plus parse-only fallback), and Flash/RAM delta tracking.

---

## Why `arduino-mcp`?

- **Safe `arduino-cli` v1 Automation & Typed Diagnostics:** Direct `exec.CommandContext` argv execution (no `cmd /c` or `sh -c`), strict FQBN/port/hex allowlists, per-`build_path` compile serialization, `--clean` data-loss guards, and typed compile failures (`CORE_NOT_INSTALLED`, `LIBRARY_MISSING`) with copy-paste `arduino-cli` install/search hints.
- **Zero-Friction Smart Workflows:** Automatically infers omitted `fqbn` (`sketch.yaml` → `.arduino-mcp-manifest.json` → unique `board_list` board) and `port` (unique active monitor session → unique `board_list` port) with structured candidate lists when ambiguous; supports one-shot `sketch_upload` (`compile_first: true` + `wait_boot_ms` boot-log capture).
- **Bidirectional Exclusive Serial Ownership FSM:** Enforces `closed -> monitoring -> releasing -> uploading -> monitoring` per normalized port key, preventing Windows `WinError 5` / `Access is denied` upload conflicts, supporting USB-CDC port re-enumeration, bounded TX writes (`write`), DTR/RTS modem resets (`esp32` | `dtr` | `rts`), long-poll reads (`wait_ms` + `until_pattern`), and a memory-bounded O(1) circular ring buffer.
- **Automated Serial Heuristics:** Detects boot loops, wrong baud rates (4 KiB raw-byte bad-byte ratio window), serial silence, and crash markers directly from live buffered serial traffic.
- **ESP32 / ESP8266 Crash Decoding (Symbolicated & Parse-Only):** Parses Xtensa Guru Meditation backtraces, RISC-V stack dumps (`ESP32-C3`/`C6`/`H2`/`P4`), ESP8266 `Exception (0..29)` dumps, watchdog/brownout banners, and truncated logs. When `sketch_path` is provided, discovers `addr2line` under `Arduino15/packages/` and refuses stale `.elf` binaries unless overridden (`allow_stale_elf: true`); when `sketch_path` is omitted, returns an instant parse-only breakdown (`symbolicated: false`) with an actionable hint.
- **Multi-Root Workspace Confinement:** Accepts one or more roots via repeatable `--workspace` flags, OS path-list `ARDUINO_MCP_WORKSPACE`, or optional async coalesced MCP `roots/list` sync (with strict RFC 8089 local `file://` validation).
- **Flash/RAM Reporting, Compact Output & Metadata Cache:** Parses structured `executable_sections_size` (with `compiler_out` fallback), tracks build-to-build deltas and warn/critical thresholds, returns compact compile summaries by default (`verbose: true` opt-in), and TTL-caches `version` / `config dump` / `core list` for 30s (`refresh: true` to bypass).

---

## Quick Start

### CLI Usage

Running `arduino-mcp` with no arguments (or `arduino-mcp serve`) starts the MCP stdio server (emitting a one-line notice to `stderr` when launched from an interactive terminal):

```bash
# Print version or usage help
arduino-mcp --version
arduino-mcp --help

# Run the MCP stdio server with pinned workspace root(s)
arduino-mcp serve --workspace /path/to/sketches --workspace /path/to/shared-libs

# Diagnose local arduino-cli, workspace(s), cores, boards, and addr2line toolchains
arduino-mcp doctor
arduino-mcp doctor --json --workspace /path/to/sketches

# Generate ready-to-paste MCP client config (dry-run by default)
arduino-mcp init --client antigravity
arduino-mcp init --client claude --workspace /path/to/sketches
arduino-mcp init --client cursor --write   # atomically merges without altering sibling servers
```

When `ARDUINO_MCP_CLI_PATH` is unset, `arduino-mcp` safely auto-discovers `arduino-cli` in strict order, rejecting shell/script shims:

1. **`PATH`**
2. **Bundled Arduino IDE 2** install directories
3. **Standard user bin directories:**
   - **Windows:** `%USERPROFILE%\go\bin\arduino-cli.exe` → `%LOCALAPPDATA%\Arduino15\arduino-cli.exe`
   - **macOS:** `/opt/homebrew/bin/arduino-cli` → `/usr/local/bin/arduino-cli` → `~/go/bin/arduino-cli` → `~/.local/bin/arduino-cli`
   - **Linux:** `~/.local/bin/arduino-cli` → `~/go/bin/arduino-cli` → `/usr/local/bin/arduino-cli`

### Prerequisites

- **Go `1.25+`** (pure Go, `CGO_ENABLED=0` — no C compiler required).
- **For live hardware workflows (optional):** [`arduino-cli`](https://arduino.github.io/arduino-cli/) `>= 1.0` and matching board cores (`esp32:esp32`, `esp8266:esp8266`, `arduino:avr`, etc.) for compiling, flashing, and `addr2line` symbolication.
  > All unit, component, and benchmark tests run 100% deterministically offline without physical hardware or `arduino-cli` installed.

### Install

**Pre-built binaries (no Go toolchain required):**

Download the archive for your OS/architecture (`windows`, `linux`, `darwin` — `amd64`/`arm64`) and verify against `checksums.txt` on the [GitHub Releases](https://github.com/leonardodslourenco/arduino-mcp/releases) page, then place `arduino-mcp` on `PATH`.

**Via Go:**

```bash
go install github.com/leonardodslourenco/arduino-mcp/cmd/arduino-mcp@latest
```

Ensure your Go bin directory (`$(go env GOPATH)/bin` or `%USERPROFILE%\go\bin`) is on `PATH`.

### Build from Source

**Windows (PowerShell):**

```powershell
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w" -o .\bin\arduino-mcp.exe .\cmd\arduino-mcp
```

**Linux / macOS:**

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/arduino-mcp ./cmd/arduino-mcp
```

---

## MCP Client Setup & Multi-Root Workspaces

`arduino-mcp` communicates over standard **MCP stdio** (`stdout` carries strictly JSON-RPC frames; structured JSON logs go exclusively to `stderr`).

### Workspace Root Precedence

Roots are resolved in strict order:

1. **`--workspace` CLI flag(s)** *(repeatable; pinned — disables MCP `roots/list` override)*
2. **`ARDUINO_MCP_WORKSPACE` env var** *(OS path-list separated: `;` on Windows, `:` on Unix; pinned)*
3. **Optional MCP `roots/list` sync** *(unpinned; async coalesced refresh on client-advertised `roots` and `roots/list_changed`)*
4. **Current working directory (`cwd`)** *(fallback)*

Every root is strictly confined and validated: non-`file://` URIs, remote-host URIs, UNC paths, NUL bytes, symlink/junction escapes, and bare OS filesystem roots (`/` or `C:\`) are rejected. Managed builds are written under the owning root at `<root>/.arduino-mcp/build/<sketch-hash>`.

### Generic MCP Clients (Claude Desktop, Cursor, Windsurf, etc.)

Use `arduino-mcp init --client <antigravity|claude|cursor|generic>` to generate (or `--write` to atomically merge) this entry:

```json
{
  "mcpServers": {
    "arduino-mcp": {
      "command": "arduino-mcp",
      "args": ["serve"],
      "env": {
        "ARDUINO_MCP_WORKSPACE": "/path/to/your/sketches",
        "ARDUINO_MCP_LOG_LEVEL": "info"
      }
    }
  }
}
```

> On Windows, escape backslashes in JSON paths (e.g. `"C:\\Users\\you\\sketches"`), and separate multiple roots with `;` (`:` on Linux/macOS). Omit `ARDUINO_MCP_WORKSPACE` to allow MCP `roots/list` synchronization or fall back to `cwd`.

### Antigravity Plugin Bundle

A self-contained Antigravity plugin bundle is included in [`plugins/arduino-mcp/`](plugins/arduino-mcp/):

- [`plugin.json`](plugins/arduino-mcp/plugin.json) — Strict top-level plugin manifest metadata (`1.2.0`) and suggested prompts.
- [`mcp_config.json`](plugins/arduino-mcp/mcp_config.json) — Stdio server entry launching `arduino-mcp` from `PATH`.
- [`skills/`](plugins/arduino-mcp/skills/) — `arduino-triage`, `esp-crash-decode`, and `serial-port-recovery`.
- [`rules/AGENTS.md`](plugins/arduino-mcp/rules/AGENTS.md) — Non-destructive serial, upload coordination, and ELF freshness rules.

Validate the plugin bundle (requires the `agy` CLI):

```bash
agy plugin validate --strict ./plugins/arduino-mcp
```

---

## MCP Tools (12)

Every tool declares explicit MCP `ToolAnnotations` (`readOnlyHint`, `destructiveHint`, `idempotentHint`, `openWorldHint`) so MCP clients can distinguish read-only diagnostics from mutating or flashing actions. All tools run locally (`openWorld: false`).

| Tool | Annotations | Description |
| :--- | :--- | :--- |
| `doctor_environment_check` | `readOnly`, `idempotent` | Reports `arduino-cli` path/`cli_discovery_source`/version, `data_dir`, `installed_cores`, `workspace_root`/`workspace_roots`/`workspace_source`, active serial sessions, and `addr2line` toolchains (`found`/`not_installed`/`error`). TTL-cached (30s); pass `refresh: true` to bypass. |
| `board_list` | `readOnly`, `idempotent` | Lists connected boards/ports enriched with live serial monitor ownership state, baud rate, and buffered entry count. |
| `sketch_compile` | `idempotent` | Compiles a sketch (serialized per `build_path`), records full `.arduino-mcp-manifest.json` on disk, and persists Flash/RAM metrics. `fqbn` is optional (inferred when omitted). Returns a compact summary (`source_count`, omitting `manifest.sources` and `compiler_out` on success) unless `verbose: true`. Classifies `CORE_NOT_INSTALLED` and `LIBRARY_MISSING` with actionable hints. |
| `sketch_upload` | `destructive` | Flashes firmware while coordinating exclusive port ownership via `WithUploadLock` (`resume_monitor: true` default, USB-CDC re-enumeration aware). Both `fqbn` and `port` are optional (inferred when omitted; never borrows another port's FQBN). Supports one-shot `compile_first: true` and `wait_boot_ms` (`0–5000`) to capture post-upload `boot_logs`. |
| `serial_monitor_start` | mutating, non-destructive | Starts exclusive background serial monitoring on a port (`115200` baud default) with a bounded ring buffer. `port` is optional (inferred when omitted). |
| `serial_monitor_read` | `readOnly`, `idempotent` | Reads buffered log entries with monotonic cursors (`next_cursor`, `oldest_available`, `cursor_truncated`, `dropped_entries`). `port` is optional. Supports zero-busy-poll long-polling via `wait_ms` (`0–5000`) and `until_pattern` (RE2 regex `<= 256` bytes), returning explicit `matched: bool`. |
| `serial_monitor_write` | mutating, non-destructive | Sends bounded TX text (`<= 4,096` wire bytes) with configurable `line_ending` (`lf` default \| `crlf` \| `cr` \| `none`) to an actively monitored port. `port` is optional. Fast-fails with `PORT_BUSY_IN_STATE` if not monitoring. |
| `serial_monitor_reset` | `destructive` | Pulses DTR/RTS modem control lines (`mode`: `esp32` default \| `dtr` \| `rts`, `pulse_ms`: `10–1000` default `100`) to reset a board on an actively monitored port. `port` is optional. |
| `serial_monitor_stop` | `idempotent` | Idempotently stops serial monitoring on a port and deterministically releases its OS handle. `port` is optional. |
| `serial_diagnose` | `readOnly`, `idempotent` | Runs boot-loop, wrong-baud, serial-silence, and crash-marker heuristics against an atomic port buffer snapshot. `port` is optional. |
| `crash_decode` | `readOnly`, `idempotent` | Decodes ESP32/ESP8266 crash dumps from raw `crash_log` text or a monitored port's latest buffer. With `sketch_path`, runs freshness-gated `addr2line` symbolication; when `sketch_path` is omitted, returns parse-only exception/watchdog/register/address extraction (`symbolicated: false`) with a hint. |
| `memory_report` | `idempotent` | Returns cached Flash/RAM utilization, threshold status (`ok`/`warn`/`critical`), and deltas vs. previous build — or compiles on demand (`compile: true`, with optional inferred `fqbn`). |

### Example v1.2.0 Workflows

1. **One-shot build, flash & boot verification:** Call `sketch_upload` with `{"sketch_path": "blink", "compile_first": true, "wait_boot_ms": 2000}`. `fqbn` and `port` are inferred automatically when unambiguous, the compile runs before locking the port, the monitor releases/resumes cleanly (even across USB-CDC re-enumeration), and fresh post-upload lines return in `boot_logs` without stale pre-upload output.
2. **Interactive AT/command debugging:** Start `serial_monitor_start`, send a command via `serial_monitor_write` (`{"data": "AT+GMR", "line_ending": "crlf"}`), wait for the response with `serial_monitor_read` (`{"wait_ms": 3000, "until_pattern": "^OK$"}`), or trigger a clean reboot with `serial_monitor_reset` (`{"mode": "esp32"}`).
3. **Instant crash triage:** Pass raw serial text to `crash_decode` with no `sketch_path` for instant parse-only diagnostics (`symbolicated: false`), then add `sketch_path` after compiling to symbolicate `function` / `file:line` frames with `addr2line`.

### Stdio JSON-RPC Exchange (Real Protocol Format)

```json
// -> stdin (initialize)
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"demo-client","version":"1.0.0"}}}

// <- stdout
{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"logging":{},"tools":{"listChanged":true}},"protocolVersion":"2025-11-25","serverInfo":{"name":"arduino-mcp","title":"Arduino MCP","version":"1.2.0"}}}

// -> stdin (tools/call: serial_diagnose with invalid port)
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"serial_diagnose","arguments":{"port":"INVALID"}}}

// <- stdout (structured DoctorError)
{"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":"{\"code\":\"VALIDATION_ERROR\",\"message\":\"invalid Windows serial port \\\"INVALID\\\"\",\"hint\":\"Windows serial ports must match COM1..COM999 or \\\\\\\\.\\\\COM1..\\\\\\\\.\\\\COM999.\"}"}],"isError":true}}

// <- stderr (isolated structured slog JSON)
{"time":"2026-12-27T21:00:00.0000000Z","level":"INFO","msg":"starting arduino-mcp stdio server","version":"1.2.0","workspace":"C:\\workspace\\arduino-mcp","cli_binary":"arduino-cli","extra_build_roots":0}
```

---

## Architecture

`arduino-mcp` enforces a strict 4-layer acyclic dependency DAG (`CGO_ENABLED=0` across Windows, Linux, and macOS):

```mermaid
flowchart TD
    L4["Layer 4: cmd/arduino-mcp & internal/mcpserver (CLI, Stdio Transport, MCP Roots Sync, Panic Guard)"]
    L3["Layer 3: internal/service (DoctorService Facade & FQBN/Port Inference)"]
    L2A["internal/arduino (CLI v1 Adapter, Auto-Discovery, Error Classification)"]
    L2B["internal/artifacts (ELF & Manifest Resolver)"]
    L2C["internal/crash (ESP32/ESP8266 Parser & addr2line)"]
    L2D["internal/serialmon (Port FSM, Bidirectional I/O, RingBuffer, Heuristics)"]
    L2E["internal/memreport (Flash/RAM & Deltas)"]
    L1["Layer 1: internal/domain, internal/fsguard (Multi-Root & URI Guard), internal/execx"]

    L4 --> L3
    L3 --> L2A & L2B & L2C & L2D & L2E
    L2C --> L2B
    L2A & L2B & L2C & L2D & L2E --> L1
```

- **Layer 1 (`domain`, `fsguard`, `execx`):** Shared `DoctorError` taxonomy (incl. `CORE_NOT_INSTALLED` & `LIBRARY_MISSING`), `Clock` interface, strict FQBN/port/hex validators, `WorkspaceResolver` (`*WorkspaceGuard` & thread-safe `*WorkspaceSet`), strict RFC 8089 `ParseFileURI`, read-only root confinement, and bounded direct-argv subprocess runner with OS child-tree cleanup (Windows Job Objects / Unix process groups).
- **Layer 2 (`arduino`, `artifacts`, `crash`, `serialmon`, `memreport`):** Independent domain subsystems for `arduino-cli` v1 JSON parsing & discovery, cryptographic ELF freshness manifests, Xtensa/RISC-V/ESP8266 crash parsing & decoding, exclusive bidirectional serial ownership FSM & heuristics, and Flash/RAM memory reporting.
- **Layer 3 (`service`):** Single typed application facade composing all subsystems with upfront validation, `sketch.yaml`/manifest/board auto-inference, TTL metadata cache, and per-`build_path` compile locking.
- **Layer 4 (`mcpserver`, `cmd/arduino-mcp`):** Official `github.com/modelcontextprotocol/go-sdk` stdio server with explicit `ToolAnnotations`, deadlock-free async coalesced `roots/list` sync, boot-time `stdout` isolation, handler panic recovery, ergonomic CLI (`doctor`, `init`, `serve`), and graceful `CloseAll` teardown on `SIGINT`/`SIGTERM`/EOF.

---

## Security & Performance Highlights

- **Zero Shell Execution:** All external tools run via `exec.CommandContext` with allowlisted environments. Shell binaries (`cmd`, `powershell`, `sh`, `bash`, `wscript`, `cscript`, `mshta`, `wsl`, etc.) and Windows script/batch shims (`.bat`, `.cmd`, `.ps1`, `.vbs`, `.js`, etc. — including `PATH`-shadowed and extensionless paths) are explicitly blocked across both explicit and auto-discovered `arduino-cli` paths.
- **TOCTOU & Multi-Root Path Confinement:** Sidecar reads (`.arduino-mcp-manifest.json`, `.arduino-mcp-memory.json`) and `sketch.yaml` reads use Go `os.OpenRoot` with `Lstat`, symlink/reparse rejection, `O_NOFOLLOW | O_NONBLOCK` (Unix for sidecars), and `os.SameFile` verification. Cross-root symlinks between authorized workspace roots are rejected on ELF resolution. Rejects `..`, NUL/control bytes, UNC/device paths, remote `file://` URIs, bare OS roots (`/` or `C:\`), Windows reserved DOS names, and destructive `--clean` paths targeting the sketch directory or `.git`.
- **Bounded Memory, I/O & Graceful Teardown:**
  - Single native binary (`~9.3 MiB` stripped on `windows/amd64`), zero CGO dependencies.
  - Serial TX writes `<= 4,096` wire bytes; `wait_ms` / `wait_boot_ms` `<= 5,000` ms; `pulse_ms` `10–1,000` ms; `until_pattern` `<= 256` bytes (RE2 linear-time); `sketch.yaml` `<= 256` KiB.
  - Subprocess capture capped at 2–4 MiB (`arduino-cli`) and 2 MiB stdout / 512 KiB stderr (`addr2line`); ELF inspection capped at 64 MiB; decoded frames capped at 512; closed serial sessions capped at 64; per-port O(1) ring buffer defaults to 1 MiB / 4,096 entries.
  - Handler panics are recovered and logged to `stderr` without skipping serial handle cleanup.
- **Non-Destructive Serial Diagnostics:** Never terminates external OS processes holding a serial port; returns structured `PORT_ACCESS_DENIED` diagnostics and safe manual recovery steps.
- **Automated Security & Release Gates in CI:** GitHub Actions runs `gitleaks` secret scanning, `govulncheck`, `go test -race`, and `CGO_ENABLED=0` macOS (`darwin/arm64`, `darwin/amd64`) cross-build/`go vet` on Linux, plus `gofmt` / `CGO_ENABLED=0` build / `go vet` / `go test -count=1` on Windows; pushing a `vX.Y.Z` semver tag triggers [`.github/workflows/release.yml`](.github/workflows/release.yml) to verify and publish release archives with a SHA-256 `checksums.txt` for Windows, Linux, and macOS.

---

## Configuration

See [`.env.example`](.env.example) for a copyable reference template. All environment variables are optional:

| Variable | Default | Description |
| :--- | :--- | :--- |
| `ARDUINO_MCP_WORKSPACE` | MCP `roots/list` or `cwd` | One or more workspace roots confining sketches, builds, manifests, and memory snapshots (OS path-list separated: `;` on Windows, `:` on Unix). Setting this pins roots and disables MCP `roots/list` updates. |
| `ARDUINO_MCP_EXTRA_BUILD_ROOTS` | *(empty)* | Optional OS path-list separated (`;` on Windows, `:` on Unix) read-only external build roots for ELF/memory reads. |
| `ARDUINO_MCP_CLI_PATH` | *(auto-discovered)* | Optional explicit executable name or full path for `arduino-cli` v1. When unset, auto-discovers via `PATH` → Arduino IDE 2 → user bin directories. |
| `ARDUINO_MCP_LOG_LEVEL` | `info` | Structured JSON log level written strictly to `stderr` (`debug`, `info`, `warn`, `error`). |
| `ARDUINO_MCP_MEM_WARN_PCT` | `80` | Flash/RAM utilization warning threshold `(0, 100]`. |
| `ARDUINO_MCP_MEM_CRITICAL_PCT` | `90` | Flash/RAM utilization critical threshold `(0, 100]`, must satisfy `warn <= critical`. |

Managed builds default to `<owning-root>/.arduino-mcp/build/<sketch-hash>` (ignored in `.gitignore`).

---

## Development & Contributing

### Run Local Checks & Benchmarks

```bash
# Formatting & static analysis
gofmt -l .
go vet ./...
go vet -tags=integration ./...

# Full deterministic offline test suite (Linux/macOS with race detector)
go test -race -count=1 ./...

# Full deterministic offline test suite (Windows)
go test -count=1 ./...

# Micro-benchmarks with allocation stats
go test -run=^$ -bench=. -benchmem -benchtime=250ms ./...

# Vulnerability scan
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
```

### Optional Live `arduino-cli` Integration Tests

```bash
go test -tags=integration -v ./internal/arduino
```

### Optional Repository Git Hooks

The repository includes pure-POSIX Git hooks under [`.githooks/`](.githooks/) (zero Python required) that block direct commits/pushes to `main`/`master`, block staging `.env*` secret files (except `.env.example`), and scan staged diffs with `gitleaks` when installed:

```bash
git config core.hooksPath .githooks
```

Set `REQUIRE_GITLEAKS=1` in your environment to make `gitleaks` mandatory on every commit.

---

## License

Released under the [MIT License](LICENSE) — Copyright (c) 2026 Leonardo Lourenço.
