<div align="center">

<img src="plugins/arduino-mcp/assets/logo.svg" alt="arduino-mcp logo" width="76" height="76" />

# arduino-mcp

**Pure-Go MCP stdio server, diagnostics CLI, and Antigravity plugin for `arduino-cli` v1 (Arduino AVR, ESP32 Xtensa/RISC-V, ESP8266).**

[![CI](https://github.com/leonardodslourenco/arduino-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/leonardodslourenco/arduino-mcp/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Platforms](https://img.shields.io/badge/Platforms-Windows%20%7C%20Linux%20%7C%20macOS-blue)](#quick-start)
[![M8ven Score](https://m8ven.ai/badge/mcp/leonardodslourenco-arduino-mcp-x92n82?v=352deb5876372b731440fbf24935d86d)](https://m8ven.ai/mcp/leonardodslourenco-arduino-mcp-x92n82?s=readme)

[Quick Start](#quick-start) · [MCP Tools](#mcp-tools) · [Workflows](#workflows) · [Configuration](#configuration) · [Technical Reference](#technical-reference) · [Development](#development)

</div>

Ships as a single native binary (**~9.3 MiB** stripped on `windows/amd64`, `CGO_ENABLED=0`) with zero shell interpolation and **12 annotated MCP tools**. All unit, component, and benchmark tests run 100% deterministically offline without physical hardware.

---

## Highlights

- **Zero-friction builds & uploads:** Auto-discovers `arduino-cli`, infers `fqbn`/`port`, classifies `CORE_NOT_INSTALLED` & `LIBRARY_MISSING` with fix hints, and supports one-shot `sketch_upload` (`compile_first` + `wait_boot_ms`).
- **Exclusive bidirectional serial:** Enforces per-port ownership FSM (`monitoring ↔ uploading`) to prevent Windows `WinError 5` / `Access is denied`, with `write`, DTR/RTS `reset`, and zero-busy-poll long-poll `read`.
- **Crash decoding & serial heuristics:** Decodes ESP32 Xtensa/RISC-V & ESP8266 crashes (`addr2line` symbolicated + instant parse-only fallback) and flags boot loops, wrong baud rates, and serial silence.
- **Multi-root workspace confinement:** Supports repeatable `--workspace`, `ARDUINO_MCP_WORKSPACE`, or async MCP `roots/list` sync with strict path & symlink guards.
- **Flash/RAM delta tracking & compact output:** Tracks build-to-build memory deltas with warn/critical thresholds, compact compile output by default (`verbose: true` opt-in), and 30s metadata TTL cache.
- **Security-first pure Go:** `CGO_ENABLED=0`, direct `exec.CommandContext` argv (no shells or script shims), bounded ring buffers, and strict `stdout` JSON-RPC isolation.

---

## Quick Start

### 1. Install

**Pre-built binaries:** Download the archive for your OS/architecture (`windows`, `linux`, `darwin` — `amd64`/`arm64`), verify `checksums.txt` on [GitHub Releases](https://github.com/leonardodslourenco/arduino-mcp/releases), and place `arduino-mcp` on `PATH`.

**Via Go:**

```bash
go install github.com/leonardodslourenco/arduino-mcp/cmd/arduino-mcp@latest
```

Ensure `$(go env GOPATH)/bin` (or `%USERPROFILE%\go\bin` on Windows) is on `PATH`.

<details>
<summary><strong>Prerequisites &amp; Build from Source</strong></summary>

**Prerequisites:**
- **Go `1.25+`** (pure Go, `CGO_ENABLED=0` — no C compiler required).
- **For live hardware workflows (optional):** [`arduino-cli`](https://arduino.github.io/arduino-cli/) `>= 1.0` and matching board cores (`esp32:esp32`, `esp8266:esp8266`, `arduino:avr`, etc.) for compiling, flashing, and `addr2line` symbolication.

> All unit, component, and benchmark tests run 100% deterministically offline without physical hardware or `arduino-cli` installed.

**Windows (PowerShell):**

```powershell
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w" -o .\bin\arduino-mcp.exe .\cmd\arduino-mcp
```

**Linux / macOS:**

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/arduino-mcp ./cmd/arduino-mcp
```

</details>

### 2. Connect to your MCP Client

Generate a ready-to-paste config (dry-run by default; pass `--write` to atomically merge without altering sibling servers):

```bash
arduino-mcp init --client antigravity
arduino-mcp init --client claude --workspace /path/to/sketches
arduino-mcp init --client cursor --write
```

Supported targets: `antigravity`, `claude`, `cursor`, `generic`.

**Antigravity Plugin Bundle:** A self-contained plugin (`plugin.json` `v1.2.0`, `mcp_config.json`, `skills/`, `rules/AGENTS.md`) lives in [`plugins/arduino-mcp/`](plugins/arduino-mcp/). Validate it with:

```bash
agy plugin validate --strict ./plugins/arduino-mcp
```

<details>
<summary><strong>Manual MCP client JSON config (Claude Desktop, Cursor, Windsurf, etc.)</strong></summary>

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

</details>

### 3. Verify & Run

Running `arduino-mcp` with no arguments (or `arduino-mcp serve`) starts the MCP stdio server (emitting a one-line notice to `stderr` when launched interactively):

```bash
arduino-mcp --version
arduino-mcp --help

# Diagnose local arduino-cli, workspace(s), cores, boards, and addr2line toolchains
arduino-mcp doctor
arduino-mcp doctor --json --workspace /path/to/sketches

# Run the MCP stdio server with pinned workspace root(s)
arduino-mcp serve --workspace /path/to/sketches --workspace /path/to/shared-libs
```

<details>
<summary><strong>How <code>arduino-cli</code> auto-discovery &amp; multi-root workspace resolution work</strong></summary>

**`arduino-cli` auto-discovery order** (when `ARDUINO_MCP_CLI_PATH` is unset; shell/script shims are rejected):

1. **`PATH`**
2. **Bundled Arduino IDE 2** install directories
3. **Standard user bin directories:**
   - **Windows:** `%USERPROFILE%\go\bin\arduino-cli.exe` → `%LOCALAPPDATA%\Arduino15\arduino-cli.exe`
   - **macOS:** `/opt/homebrew/bin/arduino-cli` → `/usr/local/bin/arduino-cli` → `~/go/bin/arduino-cli` → `~/.local/bin/arduino-cli`
   - **Linux:** `~/.local/bin/arduino-cli` → `~/go/bin/arduino-cli` → `/usr/local/bin/arduino-cli`

**Workspace root precedence:**

1. **`--workspace` CLI flag(s)** *(repeatable; pinned — disables MCP `roots/list` override)*
2. **`ARDUINO_MCP_WORKSPACE` env var** *(OS path-list separated: `;` on Windows, `:` on Unix; pinned)*
3. **Optional MCP `roots/list` sync** *(unpinned; async coalesced refresh on client-advertised `roots` and `roots/list_changed`, strict RFC 8089 local `file://` validation)*
4. **Current working directory (`cwd`)** *(fallback)*

Every root is strictly confined: non-`file://` URIs, remote-host URIs, UNC paths, NUL bytes, symlink/junction escapes, and bare OS roots (`/` or `C:\`) are rejected. Managed builds are written under `<owning-root>/.arduino-mcp/build/<sketch-hash>`.

</details>

---

## MCP Tools

All **12 tools** declare explicit MCP `ToolAnnotations` (`readOnlyHint`, `destructiveHint`, `idempotentHint`, `openWorldHint`) and run strictly locally (`openWorld: false`).

| Tool | Annotations | Summary |
| :--- | :--- | :--- |
| `doctor_environment_check` | `readOnly`, `idempotent` | Reports `arduino-cli`, cores, workspaces, active serial sessions, and `addr2line` toolchains. |
| `board_list` | `readOnly`, `idempotent` | Lists connected boards/ports enriched with live monitor state, baud rate, and buffer count. |
| `sketch_compile` | `idempotent` | Compiles a sketch, saves manifest/memory metrics, and classifies missing core/library errors. |
| `sketch_upload` | `destructive` | Flashes firmware with exclusive port lock, optional `compile_first`, and post-upload `boot_logs`. |
| `serial_monitor_start` | `mutating` | Starts exclusive background serial monitoring with a bounded ring buffer. |
| `serial_monitor_read` | `readOnly`, `idempotent` | Reads buffered entries via monotonic cursors with optional long-polling and regex match. |
| `serial_monitor_write` | `mutating` | Sends bounded TX text with configurable line ending to an actively monitored port. |
| `serial_monitor_reset` | `destructive` | Pulses DTR/RTS modem control lines (`esp32`, `dtr`, `rts`) to reset the connected board. |
| `serial_monitor_stop` | `idempotent` | Stops serial monitoring idempotently and deterministically releases the OS port handle. |
| `serial_diagnose` | `readOnly`, `idempotent` | Runs boot-loop, wrong-baud, serial-silence, and crash-marker heuristics on buffered logs. |
| `crash_decode` | `readOnly`, `idempotent` | Decodes ESP32/ESP8266 crashes (`addr2line` symbolicated with `sketch_path`, or parse-only). |
| `memory_report` | `idempotent` | Reports Flash/RAM usage, warn/critical thresholds, and build-to-build deltas. |

---

## Workflows

1. **One-shot build, flash & boot check:** Call `sketch_upload` with `{"sketch_path": "blink", "compile_first": true, "wait_boot_ms": 2000}`. `fqbn` and `port` are inferred automatically when unambiguous, compiling happens before locking the port, monitoring releases/resumes cleanly (USB-CDC aware), and fresh post-upload lines return in `boot_logs`.
2. **Interactive serial / AT debugging:** Call `serial_monitor_start` → `serial_monitor_write` (`{"data": "AT+GMR", "line_ending": "crlf"}`) → `serial_monitor_read` (`{"wait_ms": 3000, "until_pattern": "^OK$"}`) → `serial_monitor_reset` (`{"mode": "esp32"}`).
3. **Instant crash triage (parse-only → symbolicated):** Call `crash_decode` without `sketch_path` for instant `symbolicated: false` exception/register extraction, then pass `sketch_path` after compiling to symbolicate `function` / `file:line` frames with `addr2line`.

---

## Configuration

See [`.env.example`](.env.example) for a copyable template. All environment variables are optional:

| Variable | Default | Description |
| :--- | :--- | :--- |
| `ARDUINO_MCP_WORKSPACE` | MCP `roots/list` or `cwd` | Workspace root(s) confining sketches, builds, manifests, and memory snapshots (`;` Windows, `:` Unix). Pins roots when set. |
| `ARDUINO_MCP_EXTRA_BUILD_ROOTS` | *(empty)* | Read-only external build roots for ELF/memory reads (`;` Windows, `:` Unix). |
| `ARDUINO_MCP_CLI_PATH` | *(auto-discovered)* | Explicit executable name or full path for `arduino-cli` v1. |
| `ARDUINO_MCP_LOG_LEVEL` | `info` | Structured JSON log level written strictly to `stderr` (`debug`, `info`, `warn`, `error`). |
| `ARDUINO_MCP_MEM_WARN_PCT` | `80` | Flash/RAM utilization warning threshold `(0, 100]`. |
| `ARDUINO_MCP_MEM_CRITICAL_PCT` | `90` | Flash/RAM utilization critical threshold `(0, 100]`, with `warn <= critical`. |

Managed builds default to `<owning-root>/.arduino-mcp/build/<sketch-hash>` (ignored in `.gitignore`).

---

## Technical Reference

<details>
<summary><strong>Tool parameters, auto-inference &amp; typed error reference</strong></summary>

- **Auto-inference (with structured candidates on ambiguity):**
  - `fqbn`: `sketch.yaml` → `.arduino-mcp-manifest.json` → unique `board_list` board.
  - `port`: unique active monitor session → unique `board_list` port *(never borrows another port's FQBN)*.
- **`doctor_environment_check`:** Reports `cli_discovery_source`, `version`, `data_dir`, `installed_cores`, `workspace_root`/`workspace_roots`/`workspace_source`, active serial sessions, and `addr2line` toolchains (`found`/`not_installed`/`error`). TTL-caches `version`, `config dump`, and `core list` for 30s (`refresh: true` to bypass).
- **`sketch_compile`:** Serialized per `build_path`; writes full `.arduino-mcp-manifest.json` on disk; returns compact summary (`source_count`, omitting `manifest.sources` and `compiler_out` on success) unless `verbose: true`. Classifies `CORE_NOT_INSTALLED` and `LIBRARY_MISSING` with copy-paste `arduino-cli` install/search hints. Guards `--clean` against sketch dir or `.git`.
- **`sketch_upload`:** Coordinates exclusive port ownership via `WithUploadLock` FSM (`closed -> monitoring -> releasing -> uploading -> monitoring`), `resume_monitor: true` default, USB-CDC port re-enumeration aware. Supports `compile_first: true` and `wait_boot_ms` (`0–5000`) to capture fresh `boot_logs` without stale pre-upload output.
- **`serial_monitor_start` / `stop`:** Starts at `115200` baud default with a bounded O(1) ring buffer; `stop` is idempotent.
- **`serial_monitor_read`:** Monotonic cursors (`next_cursor`, `oldest_available`, `cursor_truncated`, `dropped_entries`). Zero-busy-poll long-polling via `wait_ms` (`0–5000`) and `until_pattern` (RE2 regex `<= 256` B), returning explicit `matched: bool`.
- **`serial_monitor_write`:** Bounded TX (`<= 4,096` wire bytes), `line_ending` (`lf` default | `crlf` | `cr` | `none`). Fast-fails with `PORT_BUSY_IN_STATE` if not monitoring.
- **`serial_monitor_reset`:** DTR/RTS modem control pulses (`mode`: `esp32` default | `dtr` | `rts`, `pulse_ms`: `10–1000` default `100`).
- **`serial_diagnose`:** Runs boot-loop, wrong-baud (4 KiB raw-byte bad-byte ratio window), serial-silence, and crash-marker heuristics against an atomic buffer snapshot.
- **`crash_decode`:** Parses Xtensa Guru Meditation backtraces, RISC-V stack dumps (`ESP32-C3`/`C6`/`H2`/`P4`), ESP8266 `Exception (0..29)` dumps, watchdog/brownout banners, and truncated logs from raw `crash_log` text or a monitored port's latest buffer. With `sketch_path`, discovers `addr2line` under `Arduino15/packages/` and refuses stale `.elf` binaries unless `allow_stale_elf: true`; without `sketch_path`, returns parse-only breakdown (`symbolicated: false`) with an actionable hint.
- **`memory_report`:** Parses structured `executable_sections_size` (with `compiler_out` fallback), tracks thresholds (`ok`/`warn`/`critical`) and deltas vs. previous build; supports on-demand `compile: true` with optional inferred `fqbn`.

</details>

<details>
<summary><strong>Stdio JSON-RPC exchange &amp; stderr logging</strong></summary>

`stdout` carries strictly JSON-RPC frames; structured `slog` JSON logs go exclusively to `stderr`.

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

</details>

<details>
<summary><strong>Architecture (4-layer acyclic DAG)</strong></summary>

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

</details>

<details>
<summary><strong>Security model, TOCTOU confinement &amp; resource limits</strong></summary>

- **Zero shell execution:** All external tools run via `exec.CommandContext` with allowlisted environments. Shell binaries (`cmd`, `powershell`, `sh`, `bash`, `wscript`, `cscript`, `mshta`, `wsl`, etc.) and Windows script/batch shims (`.bat`, `.cmd`, `.ps1`, `.vbs`, `.js`, etc. — including `PATH`-shadowed and extensionless paths) are explicitly blocked across both explicit and auto-discovered `arduino-cli` paths.
- **TOCTOU & multi-root path confinement:** Sidecar reads (`.arduino-mcp-manifest.json`, `.arduino-mcp-memory.json`) and `sketch.yaml` reads use Go `os.OpenRoot` with `Lstat`, symlink/reparse rejection, `O_NOFOLLOW | O_NONBLOCK` (Unix for sidecars), and `os.SameFile` verification. Cross-root symlinks between authorized workspace roots are rejected on ELF resolution. Rejects `..`, NUL/control bytes, UNC/device paths, remote `file://` URIs, bare OS roots (`/` or `C:\`), Windows reserved DOS names, and destructive `--clean` paths targeting the sketch directory or `.git`.
- **Bounded memory, I/O & graceful teardown:**
  - Single native binary (`~9.3 MiB` stripped on `windows/amd64`), zero CGO dependencies.
  - Serial TX writes `<= 4,096` wire bytes; `wait_ms` / `wait_boot_ms` `<= 5,000` ms; `pulse_ms` `10–1,000` ms; `until_pattern` `<= 256` bytes (RE2 linear-time); `sketch.yaml` `<= 256` KiB.
  - Subprocess capture capped at 2–4 MiB (`arduino-cli`) and 2 MiB stdout / 512 KiB stderr (`addr2line`); ELF inspection capped at 64 MiB; decoded frames capped at 512; closed serial sessions capped at 64; per-port O(1) ring buffer defaults to 1 MiB / 4,096 entries.
  - Handler panics are recovered and logged to `stderr` without skipping serial handle cleanup.
- **Non-destructive serial diagnostics:** Never terminates external OS processes holding a serial port; returns structured `PORT_ACCESS_DENIED` diagnostics and safe manual recovery steps.
- **CI & release gates:** GitHub Actions runs `gitleaks` secret scanning, `govulncheck`, `go test -race`, and `CGO_ENABLED=0` macOS (`darwin/arm64`, `darwin/amd64`) cross-build/`go vet` on Linux, plus `gofmt` / `CGO_ENABLED=0` build / `go vet` / `go test -count=1` on Windows. Pushing a `vX.Y.Z` tag triggers [`.github/workflows/release.yml`](.github/workflows/release.yml) to verify and publish release archives with a SHA-256 `checksums.txt` for Windows, Linux, and macOS.

</details>

---

## Development

```bash
# Formatting & static analysis
gofmt -l .
go vet ./...
go vet -tags=integration ./...

# Full deterministic offline test suite
go test -race -count=1 ./...   # Linux / macOS
go test -count=1 ./...         # Windows

# Micro-benchmarks & vulnerability scan
go test -run=^$ -bench=. -benchmem -benchtime=250ms ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

# Optional live arduino-cli integration tests
go test -tags=integration -v ./internal/arduino
```

**Optional Git hooks:** Enable the pure-POSIX hooks in [`.githooks/`](.githooks/) (blocks direct commits/pushes to `main`/`master`, `.env*` secrets except `.env.example`, and runs `gitleaks` when installed; set `REQUIRE_GITLEAKS=1` to require it):

```bash
git config core.hooksPath .githooks
```

---

## License

Released under the [MIT License](LICENSE) — Copyright (c) 2026 Leonardo Lourenço.
