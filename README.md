# arduino-mcp

[![CI](https://github.com/leonardodslourenco/arduino-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/leonardodslourenco/arduino-mcp/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Platforms](https://img.shields.io/badge/Platforms-Windows%20%7C%20Linux%20%7C%20macOS-blue)](#quick-start)
[![M8ven Score](https://m8ven.ai/badge/mcp/leonardodslourenco-arduino-mcp-x92n82?v=352deb5876372b731440fbf24935d86d)](https://m8ven.ai/mcp/leonardodslourenco-arduino-mcp-x92n82?s=readme)

A lightweight, pure-Go (`CGO_ENABLED=0`) **Model Context Protocol (MCP) stdio server**, embedded diagnostics engine, and **Antigravity plugin** for `arduino-cli` v1 (Arduino AVR, ESP32 Xtensa/RISC-V, and ESP8266).

Ships as a single native binary (~13 MiB) with zero shell interpolation, workspace path confinement, cryptographic `.elf` freshness verification, exclusive serial port ownership, crash backtrace symbolication, and Flash/RAM delta tracking.

---

## Why `arduino-mcp`?

- **Safe `arduino-cli` v1 Automation:** Direct `exec.CommandContext` argv execution (no `cmd /c` or `sh -c`), strict FQBN/port/hex allowlists, `--clean` data-loss guards, and workspace confinement.
- **Freshness-Gated ESP32 / ESP8266 Crash Decoding:** Parses Xtensa Guru Meditation backtraces, RISC-V stack dumps (`ESP32-C3`/`C6`/`H2`/`P4`), ESP8266 `Exception (0..29)` dumps, watchdog/brownout banners, and truncated logs; discovers `addr2line` under `Arduino15/packages/` and refuses stale `.elf` binaries unless explicitly overridden (`allow_stale_elf: true`).
- **Exclusive Serial Port Ownership FSM:** Enforces `closed -> monitoring -> releasing -> uploading -> monitoring` per normalized port key, preventing Windows `WinError 5` / `Access is denied` upload conflicts, supporting USB-CDC port re-enumeration, and buffering output in a memory-bounded O(1) circular ring buffer.
- **Automated Serial Heuristics:** Detects boot loops, wrong baud rates (4 KiB raw-byte bad-byte ratio window), serial silence, and crash markers directly from live buffered serial traffic.
- **Flash & RAM Memory Reporting:** Parses structured `executable_sections_size` (with `compiler_out` fallback), classifies Flash/RAM accurately (including `.rodata` in Flash), evaluates configurable warn/critical thresholds, and computes build-to-build deltas.

---

## Quick Start

### CLI Usage

Running `arduino-mcp` with no arguments (or `arduino-mcp serve`) starts the MCP stdio server (emitting a one-line notice to `stderr` when launched from an interactive terminal):

```bash
# Print version or usage help
arduino-mcp --version
arduino-mcp --help

# Diagnose local arduino-cli, cores, boards, and addr2line toolchains directly
arduino-mcp doctor
arduino-mcp doctor --json

# Generate ready-to-paste MCP client config (dry-run by default)
arduino-mcp init --client antigravity
arduino-mcp init --client claude --workspace /path/to/sketches
arduino-mcp init --client cursor --write   # atomically merges without altering sibling servers
```

When `ARDUINO_MCP_CLI_PATH` is unset, `arduino-mcp` safely auto-discovers `arduino-cli` in order: **`PATH` → bundled Arduino IDE 2 → user bin dirs (`~/go/bin`, `~/.local/bin`, `/opt/homebrew/bin`, `/usr/local/bin`)**, rejecting shell/script shims.

### Prerequisites

- **Go `1.25+`** (pure Go, `CGO_ENABLED=0` — no C compiler required).
- **For live hardware workflows (optional):** [`arduino-cli`](https://arduino.github.io/arduino-cli/) `>= 1.0` on `PATH` and matching board cores (`esp32:esp32`, `esp8266:esp8266`, `arduino:avr`, etc.) for compiling, flashing, and `addr2line` symbolication.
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
go build -o .\bin\arduino-mcp.exe .\cmd\arduino-mcp
```

**Linux / macOS:**

```bash
CGO_ENABLED=0 go build -o ./bin/arduino-mcp ./cmd/arduino-mcp
```

---

## MCP Client Setup

`arduino-mcp` communicates over standard **MCP stdio** (`stdout` carries strictly JSON-RPC frames; structured JSON logs go exclusively to `stderr`).

### Generic MCP Clients (Claude Desktop, Cursor, Windsurf, etc.)

Add `arduino-mcp` to your client's `mcpServers` configuration:

```json
{
  "mcpServers": {
    "arduino-mcp": {
      "command": "arduino-mcp",
      "args": [],
      "env": {
        "ARDUINO_MCP_WORKSPACE": "/path/to/your/sketches",
        "ARDUINO_MCP_LOG_LEVEL": "info"
      }
    }
  }
}
```

> On Windows, escape backslashes in JSON paths (e.g. `"C:\\Users\\you\\sketches"`). If `ARDUINO_MCP_WORKSPACE` is omitted, it defaults to the server's current working directory.

### Antigravity Plugin Bundle

A self-contained Antigravity plugin bundle is included in [`plugins/arduino-mcp/`](plugins/arduino-mcp/):

- [`plugin.json`](plugins/arduino-mcp/plugin.json) — Strict top-level plugin manifest metadata and suggested prompts.
- [`mcp_config.json`](plugins/arduino-mcp/mcp_config.json) — Stdio server entry launching `arduino-mcp` from `PATH`.
- [`skills/`](plugins/arduino-mcp/skills/) — `arduino-triage`, `esp-crash-decode`, and `serial-port-recovery`.
- [`rules/AGENTS.md`](plugins/arduino-mcp/rules/AGENTS.md) — Non-destructive serial, upload coordination, and ELF freshness rules.

Validate the plugin bundle (requires the `agy` CLI):

```bash
agy plugin validate --strict ./plugins/arduino-mcp
```

---

## MCP Tools (10)

Every tool declares explicit MCP `ToolAnnotations` (`readOnlyHint`, `destructiveHint`, `idempotentHint`, `openWorldHint`) so MCP clients can distinguish read-only diagnostics from mutating or flashing actions.

| Tool | Description |
| :--- | :--- |
| `doctor_environment_check` | Checks `arduino-cli` path/discovery source/version, `data_dir`, installed cores (`installed_cores`), workspace confinement, active serial sessions, and `addr2line` toolchains (`found`/`not_installed`/`error`). Results are TTL-cached (30s) with `refresh: true` to bypass cache. |
| `board_list` | Lists connected boards/ports enriched with live serial monitor ownership state and baud rate. |
| `sketch_compile` | Compiles a sketch inside the workspace (serialized per `build_path`), records full `.arduino-mcp-manifest.json` on disk, and persists Flash/RAM metrics. Returns a compact summary (`source_count`, omitting `manifest.sources` and `compiler_out` on success) unless `verbose: true`. |
| `sketch_upload` | Flashes firmware while coordinating exclusive port ownership via `PortCoordinator.WithUploadLock` (`resume_monitor: true` by default, USB-CDC migration aware). |
| `serial_monitor_start` | Starts exclusive background serial monitoring on a port (`115200` baud default) with a bounded ring buffer. |
| `serial_monitor_read` | Reads buffered log entries with monotonic cursors (`next_cursor`, `oldest_available`, `cursor_truncated`, `dropped_entries`). |
| `serial_monitor_stop` | Idempotently stops serial monitoring on a port and deterministically releases its OS handle. |
| `serial_diagnose` | Runs boot-loop, wrong-baud, serial-silence, and crash-marker heuristics against an atomic port buffer snapshot. |
| `crash_decode` | Parses and symbolicates ESP32/ESP8266 crash dumps from raw `crash_log` text or a monitored port's latest buffer with ELF freshness checks. |
| `memory_report` | Returns cached Flash/RAM utilization, threshold status (`ok`/`warn`/`critical`), and deltas vs. previous build — or compiles on demand (`compile: true`). |

### Example Diagnostic Workflow

1. Run `doctor_environment_check` and `board_list` to verify `arduino-cli`, detected ports, and toolchains.
2. Run `sketch_compile` to build into `.arduino-mcp/build/<sketch-hash>`, write the freshness manifest, and check Flash/RAM deltas.
3. Run `serial_monitor_start` on `COM5` (or `/dev/ttyUSB0`), then `sketch_upload` — `arduino-mcp` releases the COM handle, flashes the board, waits for reset, and resumes monitoring automatically.
4. Run `serial_diagnose` to catch boot loops, wrong baud rates, or crash banners; if a crash occurred, run `crash_decode` directly against the buffered serial port to obtain symbolicated `function` / `file:line` frames.

### Stdio JSON-RPC Exchange (Real Binary Capture)

```json
// -> stdin (initialize)
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"demo-client","version":"1.0.0"}}}

// <- stdout
{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"logging":{},"tools":{"listChanged":true}},"protocolVersion":"2025-03-26","serverInfo":{"name":"arduino-mcp","title":"Arduino MCP","version":"1.1.0"}}}

// -> stdin (tools/call: serial_diagnose with invalid port)
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"serial_diagnose","arguments":{"port":"INVALID"}}}

// <- stdout (structured DoctorError)
{"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":"{\"code\":\"VALIDATION_ERROR\",\"message\":\"invalid Windows serial port \\\"INVALID\\\"\",\"hint\":\"Windows serial ports must match COM1..COM999 or \\\\\\\\.\\\\COM1..\\\\\\\\.\\\\COM999.\"}"}],"isError":true}}

// <- stderr (isolated structured slog JSON)
{"time":"2026-12-23T20:33:40.6207822Z","level":"INFO","msg":"starting arduino-mcp stdio server","version":"1.1.0","workspace":"C:\\workspace\\arduino-mcp","cli_binary":"arduino-cli","extra_build_roots":0}
```

---

## Architecture

`arduino-mcp` enforces a strict 4-layer acyclic dependency DAG (`CGO_ENABLED=0` across Windows, Linux, and macOS):

```mermaid
flowchart TD
    L4["Layer 4: cmd/arduino-mcp & internal/mcpserver (Stdio Transport, Panic Guard)"]
    L3["Layer 3: internal/service (DoctorService Facade)"]
    L2A["internal/arduino (CLI v1 Adapter)"]
    L2B["internal/artifacts (ELF & Manifest Resolver)"]
    L2C["internal/crash (ESP32/ESP8266 Parser & addr2line)"]
    L2D["internal/serialmon (Port FSM, RingBuffer, Heuristics)"]
    L2E["internal/memreport (Flash/RAM & Deltas)"]
    L1["Layer 1: internal/domain, internal/fsguard, internal/execx"]

    L4 --> L3
    L3 --> L2A & L2B & L2C & L2D & L2E
    L2C --> L2B
    L2A & L2B & L2C & L2D & L2E --> L1
```

- **Layer 1 (`domain`, `fsguard`, `execx`):** Shared `DoctorError` taxonomy, `Clock` interface, strict FQBN/port/hex validators, canonical workspace & read-only root confinement, and bounded direct-argv subprocess runner with OS child-tree cleanup (Windows Job Objects / Unix process groups).
- **Layer 2 (`arduino`, `artifacts`, `crash`, `serialmon`, `memreport`):** Independent domain subsystems for `arduino-cli` v1 JSON parsing, cryptographic ELF freshness manifests, Xtensa/RISC-V/ESP8266 crash decoding, exclusive serial ownership FSM & heuristics, and Flash/RAM memory reporting.
- **Layer 3 (`service`):** Single typed application facade composing all subsystems with upfront validation.
- **Layer 4 (`mcpserver`, `cmd/arduino-mcp`):** Official `github.com/modelcontextprotocol/go-sdk` stdio server with boot-time `stdout` isolation, handler panic recovery, and graceful `CloseAll` teardown on `SIGINT`/`SIGTERM`/EOF.

---

## Security & Performance Highlights

- **Zero Shell Execution:** All external tools run via `exec.CommandContext` with allowlisted environments. Shell binaries (`cmd`, `powershell`, `sh`, `bash`, `wscript`, `cscript`, `mshta`, `wsl`, etc.) and Windows script/batch shims (`.bat`, `.cmd`, `.ps1`, `.vbs`, `.js`, etc. — including `PATH`-shadowed and extensionless paths) are explicitly blocked.
- **TOCTOU & Path Confinement:** Sidecar reads (`.arduino-mcp-manifest.json`, `.arduino-mcp-memory.json`) use Go `os.OpenRoot` with `Lstat`, `O_NOFOLLOW | O_NONBLOCK` (Unix), and `os.SameFile` verification; ELF binaries and sketch sources use `os.OpenRoot`, `O_NONBLOCK` (Unix), and `f.Stat()` regular-file/size checks. Rejects `..`, NUL/control bytes, UNC/device paths, Windows reserved DOS names (`CON`, `PRN`, `AUX`, `NUL`, `COM0`..`9`, `LPT0`..`9`), NTFS junction escapes, and destructive `--clean` paths targeting the sketch directory or `.git`.
- **Bounded Memory & Graceful Teardown:** Hard caps on subprocess capture (2–4 MiB for `arduino-cli`, 2 MiB stdout / 512 KiB stderr for `addr2line`), ELF inspection (64 MiB), crash log window, decoded frames (512), closed serial sessions (64), and per-port O(1) circular serial ring buffers (1 MiB / 4,096 entries default). Handler panics are recovered and logged to `stderr` without skipping serial handle cleanup.
- **Non-Destructive Serial Diagnostics:** Never terminates external OS processes holding a serial port; returns structured `PORT_ACCESS_DENIED` diagnostics and safe manual recovery steps.
- **Automated Security & Release Gates in CI:** GitHub Actions runs `gitleaks` secret scanning, `govulncheck`, `go test -race`, and `CGO_ENABLED=0` macOS (`darwin/arm64`, `darwin/amd64`) cross-build/`go vet` on Linux, plus `gofmt` / `CGO_ENABLED=0` build / `go vet` / `go test -count=1` on Windows; pushing a `vX.Y.Z` semver tag triggers [`.github/workflows/release.yml`](.github/workflows/release.yml) to verify and publish release archives with a SHA-256 `checksums.txt` for Windows, Linux, and macOS.

---

## Configuration

See [`.env.example`](.env.example) for a copyable reference template. All environment variables are optional:

| Variable | Default | Description |
| :--- | :--- | :--- |
| `ARDUINO_MCP_WORKSPACE` | Current working directory | Workspace root confining sketches, build directories, manifests, and memory snapshots. |
| `ARDUINO_MCP_EXTRA_BUILD_ROOTS` | *(empty)* | Optional OS path-list separated (`;` on Windows, `:` on Unix) read-only external build roots for ELF/memory reads. |
| `ARDUINO_MCP_CLI_PATH` | `arduino-cli` | Executable name or full path for `arduino-cli` v1. |
| `ARDUINO_MCP_LOG_LEVEL` | `info` | Structured JSON log level written strictly to `stderr` (`debug`, `info`, `warn`, `error`). |
| `ARDUINO_MCP_MEM_WARN_PCT` | `80` | Flash/RAM utilization warning threshold `(0, 100]`. |
| `ARDUINO_MCP_MEM_CRITICAL_PCT` | `90` | Flash/RAM utilization critical threshold `(0, 100]`, must satisfy `warn <= critical`. |

Managed builds default to `<workspace>/.arduino-mcp/build/<sketch-hash>` (ignored in `.gitignore`).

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
