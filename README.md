<div align="center">

<img src="plugins/arduino-mcp/assets/logo.svg" alt="arduino-mcp logo" width="76" height="76" />

# arduino-mcp

**Pure-Go MCP stdio server, diagnostics CLI, and Antigravity plugin for `arduino-cli` v1 (Arduino AVR, ESP32 Xtensa/RISC-V, ESP8266).**

[![CI](https://github.com/leonardodslourenco/arduino-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/leonardodslourenco/arduino-mcp/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Platforms](https://img.shields.io/badge/Platforms-Windows%20%7C%20Linux%20%7C%20macOS-blue)](#quick-start)
[![M8ven Score](https://m8ven.ai/badge/mcp/leonardodslourenco-arduino-mcp-x92n82?v=352deb5876372b731440fbf24935d86d)](https://m8ven.ai/mcp/leonardodslourenco-arduino-mcp-x92n82?s=readme)

[Why arduino-mcp?](#why-arduino-mcp) · [Workbench UI](#embedded-arduino-workbench-mcp-app--sep-1865) · [Quick Start](#quick-start) · [MCP Tools](#mcp-tools) · [Configuration](#configuration) · [Technical Reference](#technical-reference) · [Verification Matrix](#verification-matrix) · [Development](#development)

</div>

Ships as a single native binary (**~10.1 MiB** stripped on `windows/amd64`, `CGO_ENABLED=0`, including the embedded Workbench HTML) with zero shell interpolation, zero Node.js runtime requirement, and **22 annotated MCP tools**. All Go unit, component, and benchmark tests run 100% deterministically offline without physical hardware, with an optional real-`arduino-cli` integration suite (`-tags=integration`).

---

## Why `arduino-mcp`?

Basic `arduino-cli` wrappers fail on real hardware workflows: serial monitors lock Windows `COM` ports (`WinError 5` / `Access is denied`), agents guess FQBNs or stale `.elf` binaries, and raw ESP32 Guru Meditation hex dumps are unreadable. `arduino-mcp` turns those into three deterministic agent workflows:

1. **One-shot build, flash & boot verification:** Call `sketch_upload` with `{"sketch_path": "blink", "compile_first": true, "wait_boot_ms": 2000}`. `fqbn` and `port` are inferred automatically when unambiguous, compiling finishes before locking the port, the active monitor releases and resumes cleanly (USB-CDC re-enumeration aware), and fresh post-upload lines return in `boot_logs`.
2. **Bidirectional serial without COM port conflicts:** Enforces an exclusive per-port ownership FSM (`monitoring ↔ uploading`) with bounded `serial_monitor_write` (`{"data": "AT+GMR", "line_ending": "crlf"}`), zero-busy-poll long-poll `serial_monitor_read` (`{"wait_ms": 3000, "until_pattern": "^OK$"}`), DTR/RTS `serial_monitor_reset` (`{"mode": "esp32"}`), and automated boot-loop, wrong-baud, and silence heuristics.
3. **Instant ESP32 / ESP8266 crash decoding:** Call `crash_decode` without `sketch_path` for instant parse-only exception/register extraction (`symbolicated: false`), or pass `sketch_path` to resolve exact `function` / `file:line` frames via freshness-gated `addr2line` (Xtensa, RISC-V, and ESP8266).

```text
Agent catches serial crash  ->  crash_decode(sketch_path="sensor")
                                └─ Guru Meditation (LoadProhibited) @ readSensor() sensor.cpp:42
Agent patches sensor.cpp    ->  sketch_upload(sketch_path="sensor", compile_first=true, wait_boot_ms=2000)
                                └─ auto-infers fqbn & COM port, pauses monitor, flashes, resumes monitor
                                └─ returns fresh boot_logs: "[INFO] sensor online (24.3 C)"
```

**Built for production agent use:**
- **Zero-friction discovery & guarded lifecycle:** Auto-discovers `arduino-cli`, exposes board/core/library discovery and guarded installs (`core_install`, `lib_search`, `lib_install` with no arbitrary URLs/ZIPs), classifies `CORE_NOT_INSTALLED` & `LIBRARY_MISSING` with fix hints, and caches metadata for 30s.
- **Multi-root workspace confinement:** Supports repeatable `--workspace`, `ARDUINO_MCP_WORKSPACE`, or async MCP `roots/list` sync with strict path & symlink guards.
- **Flash/RAM deltas & compact output:** Tracks build-to-build memory deltas with warn/critical thresholds and returns compact compile summaries by default (`verbose: true` opt-in).
- **Security-first pure Go & prompt-injection defense:** `CGO_ENABLED=0`, direct `exec.CommandContext` argv with curated env allowlist, bounded buffers, strict `stdout` JSON-RPC isolation, and per-call nonce + Unicode BiDi stripping on untrusted tool output.

---

## Embedded Arduino Workbench (MCP App — SEP-1865)

`arduino-mcp` embeds a single-file TypeScript MCP App UI (`ui://arduino-mcp/workbench.html`, `text/html;profile=mcp-app`) directly inside the Go binary via `//go:embed` — **no Node.js runtime or network access required**.

- **Three interactive views:** *Doctor & Boards/Libs*, *Memory & Build Delta* (with multi-build switcher and reactive circular Flash/RAM donut charts), and *Crash Backtrace Explorer* (with click-to-open workspace files via `com.google.antigravity/toggle-aux-pane` and an offline *Demo* toggle backed by `workbench_demo_data`).
- **Entrypoints & inline rendering:** Launch standalone via `open_workbench` (`aux_pane` and `global` Antigravity entrypoints), or render inline automatically alongside `doctor_environment_check`, `memory_report`, and `crash_decode`.
- **Host integration & theme isolation:** Follows host `--color-*` / `--font-sans` tokens via SEP-1865 with a built-in Light/Dark toggle, Apple-style continuous superellipse corners (`corner-shape: squircle` with graceful fallbacks), WAI-ARIA `tablist`/`tabpanel` navigation, and `prefers-reduced-motion` safety.
- **Security & fallback:** Strict empty-domain CSP (`connectDomains`/`resourceDomains`/`frameDomains`/`baseUriDomains: []`), zero `innerHTML`/`outerHTML`/`eval`, zero `localStorage`/`IndexedDB`/cookies, capability-gated host calls (`app.getHostCapabilities()`), and **100% backwards-compatible JSON/text fallback** on non-UI MCP clients.
- **Size ceiling (CI-enforced):** Embedded bundle is guarded by the `webui-drift` workflow (`<= 600 KiB` raw / `<= 150 KiB` gzipped; currently `~520 KiB` raw / `~126 KiB` gzipped).

<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/workbench-memory-dark.png" />
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/workbench-memory-light.png" />
  <img src="docs/screenshots/workbench-memory-light.png" alt="Arduino Workbench — Memory & Build Delta view with reactive circular Flash/RAM donut charts" width="820" />
</picture>

<br />

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/workbench-crash-dark.png" />
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/workbench-crash-light.png" />
  <img src="docs/screenshots/workbench-crash-light.png" alt="Arduino Workbench — Crash Backtrace Explorer with symbolicated ESP32 frames and CPU registers" width="820" />
</picture>

<sub><em>Synthetic demo snapshots (<code>workbench_demo_data</code>). Automatically switches between light and dark screenshots based on your GitHub theme.</em></sub>

</div>

---

## Quick Start

### 1. Install

**Pre-built binaries (no Go required):** Download the latest archive for your OS/architecture (`windows`, `linux`, `darwin` — `amd64`/`arm64`), verify `checksums.txt` on [GitHub Releases](https://github.com/leonardodslourenco/arduino-mcp/releases/latest), and place `arduino-mcp` on `PATH`.

**Package manager manifests (attached to every GitHub Release):**

Every release attaches ready-to-use, checksum-verified manifests generated deterministically by `scripts/gen-manifests`:

- **Scoop (Windows):** Download `arduino-mcp.json` from the release assets and install locally:
  ```powershell
  scoop install .\arduino-mcp.json
  ```
- **Homebrew (macOS / Linux):** Download `arduino-mcp.rb` from the release assets and install from formula:
  ```bash
  brew install ./arduino-mcp.rb
  ```
- **Winget (Windows):** Download the three Winget Schema `1.6.0` YAML files (`LeonardoLourenco.ArduinoMCP*.yaml`) into a folder and install locally:
  ```powershell
  winget install --manifest .\winget\
  ```

> **macOS Gatekeeper (unsigned binaries):** Release binaries are not yet Apple-notarized. If macOS blocks execution on first run, clear the quarantine attribute after verifying `checksums.txt`:
> ```bash
> xattr -d com.apple.quarantine "$(command -v arduino-mcp)"
> ```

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

**Antigravity Plugin Bundle:** A self-contained plugin (`plugin.json` `v2.0.0`, `mcp_config.json`, `skills/`, `rules/AGENTS.md`) lives in [`plugins/arduino-mcp/`](plugins/arduino-mcp/). Validate it with:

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

All **22 tools** declare explicit MCP `ToolAnnotations` (`readOnlyHint`, `destructiveHint`, `idempotentHint`, `openWorldHint`). Network-capable package tools (`core_install`, `lib_search`, `lib_install`) declare `openWorld`; all other tools run strictly locally (`openWorld: false`).

| Tool | Annotations | Summary |
| :--- | :--- | :--- |
| `doctor_environment_check` | `readOnly`, `idempotent` | Reports `arduino-cli`, cores, workspaces, active serial sessions, and `addr2line` toolchains. Renders inline in the Workbench UI when supported. |
| `board_list` | `readOnly`, `idempotent` | Lists connected boards/ports enriched with live monitor state, baud rate, and buffer count. |
| `board_listall` | `readOnly`, `idempotent` | Lists compact board definitions provided by installed Arduino cores. |
| `board_details` | `readOnly`, `idempotent` | Shows compact configuration options and programmers for a board FQBN. |
| `core_list` | `readOnly`, `idempotent` | Lists installed Arduino board platforms using the shared metadata cache. |
| `core_install` | `idempotent`, `openWorld` | Installs an Arduino core (`packager:arch[@version]`) with strict validation and safe env isolation. |
| `lib_list` | `readOnly`, `idempotent` | Lists installed Arduino libraries. |
| `lib_search` | `readOnly`, `idempotent`, `openWorld` | Searches the Arduino Library Index with bounded, untrusted-framed output. |
| `lib_install` | `idempotent`, `openWorld` | Installs a library (`Name[@version]`) from the official index with strict validation and safe env isolation. |
| `sketch_compile` | `idempotent` | Compiles a sketch, saves manifest/memory metrics, and classifies missing core/library errors. |
| `sketch_upload` | `destructive` | Flashes firmware with exclusive port lock, optional `compile_first`, and post-upload `boot_logs`. |
| `serial_monitor_start` | `mutating` | Starts exclusive background serial monitoring with a bounded ring buffer. |
| `serial_monitor_read` | `readOnly`, `idempotent` | Reads buffered entries via monotonic cursors with optional long-polling and regex match. |
| `serial_monitor_write` | `mutating` | Sends bounded TX text with configurable line ending to an actively monitored port. |
| `serial_monitor_reset` | `destructive` | Pulses DTR/RTS modem control lines (`esp32`, `dtr`, `rts`) to reset the connected board. |
| `serial_monitor_stop` | `idempotent` | Stops serial monitoring idempotently and deterministically releases the OS port handle. |
| `serial_diagnose` | `readOnly`, `idempotent` | Runs boot-loop, wrong-baud, serial-silence, and crash-marker heuristics on buffered logs. |
| `crash_decode` | `readOnly`, `idempotent` | Decodes ESP32/ESP8266 crashes (`addr2line` symbolicated with `sketch_path`, or parse-only). Renders inline in the Workbench UI when supported. |
| `memory_report` | `idempotent` | Reports Flash/RAM usage, warn/critical thresholds, and build-to-build deltas. Renders inline in the Workbench UI when supported. |
| `open_workbench` | `readOnly`, `idempotent` | Opens the interactive Arduino Workbench UI (`aux_pane` & `global` entrypoints) with bounded live snapshot data (`<= 256 KiB`). |
| `workbench_refresh` | `readOnly`, `idempotent`, `app-only` | Refreshes the Workbench snapshot from inside the embedded UI (`_meta.ui.visibility: ["app"]`). |
| `workbench_demo_data` | `readOnly`, `idempotent`, `app-only` | Returns deterministic synthetic ESP32-S3 demo data for UI previewing (`_meta.ui.visibility: ["app"]`). |

> **Prompt-injection framing:** The 8 tools that surface external/untrusted text (`serial_monitor_read`, `serial_diagnose`, `sketch_compile`, `sketch_upload`, `crash_decode`, `lib_search`, `open_workbench`, `workbench_refresh`) return unmodified JSON in `structuredContent` while wrapping `content[0]` in a per-call 64-bit `crypto/rand` nonce envelope with Unicode BiDi override/isolate runes stripped. On `isError: true`, `DoctorError` JSON is BiDi-stripped and annotated with `untrusted_output` metadata whenever external details are present.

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
| `ARDUINO_MCP_APP_HTML` | *(embedded)* | Optional local override path for the SEP-1865 Workbench HTML (regular UTF-8 `.html`/`.htm` `<= 10 MiB`, symlink-safe). |

Managed builds default to `<owning-root>/.arduino-mcp/build/<sketch-hash>` (ignored in `.gitignore`).

---

## Technical Reference

<details>
<summary><strong>Tool parameters, auto-inference &amp; typed error reference</strong></summary>

- **Auto-inference (with structured candidates on ambiguity):**
  - `fqbn`: `sketch.yaml` → `.arduino-mcp-manifest.json` → unique `board_list` board *(reuses a single `board_list` snapshot per request; supports up to 1,024-char FQBNs with safe dotted option values)*.
  - `port`: unique active monitor session → unique `board_list` port *(never borrows another port's FQBN; supports Linux `/dev/serial/by-id/*` & `/dev/serial/by-path/*` symlinks up to 256 chars)*.
- **`doctor_environment_check`:** Reports `cli_discovery_source`, `version`, `data_dir`, `installed_cores`, `workspace_root`/`workspace_roots`/`workspace_source`, active serial sessions, and `addr2line` toolchains (`found`/`not_installed`/`error`). TTL-caches `version`, `config dump`, and `core list` for 30s (`refresh: true` to bypass).
- **`board_listall` / `board_details`:** Return compact board summaries and config options/programmers (omitting noisy `build_properties`/`tools_dependencies`).
- **`core_list` / `core_install`:** `core_list` shares the 30s metadata cache. `core_install` accepts validated `packager:arch[@version]` specs (`update_index: false` default, zero `--additional-urls`, forced `ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL=false`), serializes mutating installs via context-aware `pkgLock`, invalidates `coresGen`-stamped cache entries on both success and failure, and classifies failures as `INSTALL_FAILED` with 64 KiB head+tail error details.
- **`lib_list` / `lib_search` / `lib_install`:** `lib_search` uses `--omit-releases-details` with bounded `limit` (default 25 / max 100), multi-token query validation (no leading `-`), and dual-channel untrusted-output framing. `lib_install` accepts validated `Name[@version]` specs (rejecting URLs, `git@`, paths, `.zip`/`.git`/`.tar.*`), supports opt-in `update_index` & `no_deps`, forces `ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL=false`, shares `pkgLock`, and reports failures as `INSTALL_FAILED`.
- **`sketch_compile`:** Serialized per `build_path`; writes full `.arduino-mcp-manifest.json` on disk; returns compact summary (`source_count`, omitting `manifest.sources` and `compiler_out` on success) unless `verbose: true`. Preserves UTF-8/newline-aware 64 KiB **head+tail** `compiler_err` (60% head / 40% tail) so root-cause C++ errors stay visible. Classifies `CORE_NOT_INSTALLED` and `LIBRARY_MISSING` with copy-paste `arduino-cli` install/search hints. Guards `--clean` against sketch dir or `.git`.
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
{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"logging":{},"resources":{},"tools":{"listChanged":true}},"protocolVersion":"2025-11-25","serverInfo":{"name":"arduino-mcp","title":"Arduino MCP","version":"2.0.0"}}}

// -> stdin (tools/call: serial_diagnose with invalid port)
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"serial_diagnose","arguments":{"port":"INVALID"}}}

// <- stdout (structured DoctorError)
{"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":"{\"code\":\"VALIDATION_ERROR\",\"message\":\"invalid Windows serial port \\\"INVALID\\\"\",\"hint\":\"Windows serial ports must match COM1..COM999 or \\\\\\\\.\\\\COM1..\\\\\\\\.\\\\COM999.\"}"}],"isError":true}}

// <- stderr (isolated structured slog JSON)
{"time":"2026-12-31T11:00:00.0000000Z","level":"INFO","msg":"starting arduino-mcp stdio server","version":"2.0.0","workspace":"C:\\workspace\\arduino-mcp","cli_binary":"arduino-cli","extra_build_roots":0}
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
    L2F["internal/webui (Embedded SEP-1865 Workbench Provider)"]
    L1["Layer 1: internal/domain, internal/fsguard (Multi-Root & URI Guard), internal/execx"]
    REL["Standalone Stdlib: internal/releasegen <- scripts/gen-manifests"]

    L4 --> L3
    L4 --> L2F
    L3 --> L2A & L2B & L2C & L2D & L2E
    L2C --> L2B
    L2A & L2B & L2C & L2D & L2E & L2F --> L1
```

- **Layer 1 (`domain`, `fsguard`, `execx`):** Shared `DoctorError` taxonomy (incl. `CORE_NOT_INSTALLED`, `LIBRARY_MISSING`, `INSTALL_FAILED`), `Clock` interface, strict FQBN/port/package/query/hex validators, `WorkspaceResolver` (`*WorkspaceGuard` & thread-safe `*WorkspaceSet`), shared `OpenRootRegularNoFollow`, strict RFC 8089 `ParseFileURI` & `FormatFileURI`, read-only root confinement, and bounded direct-argv subprocess runner with curated env allowlist and OS child-tree cleanup (Windows Job Objects / Unix process groups).
- **Layer 2 (`arduino`, `artifacts`, `crash`, `serialmon`, `memreport`, `webui`):** Independent domain subsystems for `arduino-cli` v1 JSON parsing, discovery & guarded package lifecycle, cryptographic ELF freshness manifests, Xtensa/RISC-V/ESP8266 crash parsing & decoding, exclusive bidirectional serial ownership FSM & heuristics, Flash/RAM memory reporting, and the embedded SEP-1865 HTML provider (`//go:embed dist/workbench.html` + validated `ARDUINO_MCP_APP_HTML` override).
- **Layer 3 (`service`):** Single typed application facade composing all subsystems with upfront validation, `sketch.yaml`/manifest/board auto-inference, generation-stamped TTL metadata cache, per-`build_path` compile locking, context-aware `pkgLock` install serialization, and bounded `WorkbenchSnapshot` (`<= 256 KiB`) + deep-cloned last-crash cache.
- **Layer 4 (`mcpserver`, `cmd/arduino-mcp`):** Official `github.com/modelcontextprotocol/go-sdk` stdio server with explicit `ToolAnnotations`, SEP-1865 resource/UI `_meta` registration, `ServerOptions.Instructions`, dual-channel prompt-injection framing (per-call nonce + BiDi stripping), deadlock-free async coalesced `roots/list` sync, boot-time `stdout` isolation, handler panic recovery, ergonomic CLI (`doctor`, `init`, `serve`), and graceful `CloseAll` teardown on `SIGINT`/`SIGTERM`/EOF.
- **Release tooling (`internal/releasegen`, `scripts/gen-manifests`):** Pure Go stdlib package-manager manifest generator producing deterministic Scoop, Homebrew, and Winget Schema `1.6.0` manifests directly from `checksums.txt`.

</details>

<details>
<summary><strong>Security model, TOCTOU confinement &amp; resource limits</strong></summary>

- **Zero shell execution & hardened env allowlist:** All external tools run via `exec.CommandContext` with an explicit static env allowlist (safe `ARDUINO_*` config/dir/cache/proxy keys, `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`, Windows `SYSTEMDRIVE`/`PROGRAMDATA`, and path-verified `COMSPEC` matching `<SYSTEMROOT|WINDIR>\system32\cmd.exe`). `ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL` is never inherited and is forced to `"false"` on installs; `ARDUINO_UPDATER_ENABLE_NOTIFICATION=false` is injected by default. Shell binaries (`cmd`, `powershell`, `sh`, `bash`, `wscript`, `cscript`, `mshta`, `wsl`, etc.) and Windows script/batch shims (`.bat`, `.cmd`, `.ps1`, `.vbs`, `.js`, etc. — including `PATH`-shadowed and extensionless paths) are explicitly blocked across both explicit and auto-discovered `arduino-cli` paths.
- **Guarded package lifecycle & prompt-injection defense:** `core_install` and `lib_install` never accept `--additional-urls`, `--git-url`, or `--zip-path`, serialize via `pkgLock`, and validate specs strictly. Untrusted external outputs (`serial_monitor_read`, `serial_diagnose`, `sketch_compile`, `sketch_upload`, `crash_decode`, `lib_search`, `open_workbench`, `workbench_refresh`) keep unmodified JSON in `structuredContent` while framing `content[0]` with a per-call 64-bit `crypto/rand` nonce boundary and stripping Unicode BiDi override/isolate runes (`ServerOptions.Instructions` declares external output untrusted).
- **TOCTOU & multi-root path confinement:** Sidecar reads (`.arduino-mcp-manifest.json`, `.arduino-mcp-memory.json`), `sketch.yaml`, and optional `ARDUINO_MCP_APP_HTML` overrides share `fsguard.OpenRootRegularNoFollow` (`os.OpenRoot` with `Lstat`, symlink/reparse rejection, `O_NOFOLLOW | O_NONBLOCK` on Unix, and `os.SameFile` verification). Cross-root symlinks between authorized workspace roots are rejected on ELF resolution. Rejects `..`, NUL/control bytes, UNC/device paths, remote `file://` URIs, bare OS roots (`/` or `C:\`), Windows reserved DOS names, and destructive `--clean` paths targeting the sketch directory or `.git`.
- **Bounded memory, I/O & graceful teardown:**
  - Single native binary (`~10.1 MiB` stripped on `windows/amd64`), zero CGO dependencies, embedded Workbench HTML `<= 600 KiB` raw / `<= 150 KiB` gzipped (hard Go ceiling `10 MiB`), `WorkbenchSnapshot <= 256 KiB`.
  - Serial TX writes `<= 4,096` wire bytes; `wait_ms` / `wait_boot_ms` `<= 5,000` ms; `pulse_ms` `10–1,000` ms; `until_pattern` `<= 256` bytes (RE2 linear-time); `sketch.yaml` `<= 256` KiB; `compiler_err` / install failure details capped at 64 KiB (head+tail).
  - Subprocess capture capped at 2–4 MiB (`arduino-cli`) and 2 MiB stdout / 512 KiB stderr (`addr2line`); ELF inspection capped at 64 MiB; decoded frames capped at 512; closed serial sessions capped at 64; per-port O(1) ring buffer defaults to 1 MiB / 4,096 entries.
  - Handler panics are recovered and logged to `stderr` without skipping serial handle cleanup.
- **Non-destructive serial diagnostics:** Never terminates external OS processes holding a serial port; returns structured `PORT_ACCESS_DENIED` diagnostics and safe manual recovery steps.
- **CI & release gates:** GitHub Actions runs on pinned Go `1.27.x` and Node 24 SHA-pinned Actions: `gitleaks` secret scanning, `govulncheck`, `go test -race`, and `CGO_ENABLED=0` macOS (`darwin/arm64`, `darwin/amd64`) cross-build/`go vet` on Linux; `gofmt` / `CGO_ENABLED=0` build / `go vet` / `go test -count=1` on Windows; `webui-drift` (`npm ci`, typecheck, test, build, bundle size ceiling, and `git diff --exit-code internal/webui/dist/workbench.html`); plus a cached `integration-cli` job running real `arduino-cli` v1 tests (`arduino:avr` on PRs; additionally `esp32:esp32` on `main` pushes / `workflow_dispatch`). Pushing a `vX.Y.Z` tag triggers [`.github/workflows/release.yml`](.github/workflows/release.yml) to verify, build archives, generate Scoop/Homebrew/Winget manifests via `scripts/gen-manifests`, and attach all assets plus `checksums.txt` directly to the GitHub Release (zero external PATs).

</details>

---

## Verification Matrix

| Scope | Status | What Is Covered |
| :--- | :--- | :--- |
| **Offline unit & protocol tests** | **Locally & CI Verified** | All 14 Go packages (`go test -count=1 ./...` & `-race` on Linux), `gofmt`, `go vet`, `go vet -tags=integration`, `govulncheck`, `gitleaks`, cross-platform `CGO_ENABLED=0` builds (`windows`/`linux`/`darwin`), `internal/releasegen` manifest generation & plugin bundle checks. |
| **Embedded MCP App (Workbench UI)** | **Locally & CI Verified** | `ui/workbench` TypeScript typecheck, unit tests, static zero-`innerHTML`/storage scan, deterministic single-file Vite build + size ceiling (`webui-drift`), visual Light/Dark & `420px`/`1024px` browser checks, and live Antigravity loading (`open_workbench`). |
| **Real `arduino-cli` v1 & `addr2line`** | **Locally & CI Verified** | Cached `integration-cli` job running real `arduino-cli` v1.6.1 metadata/discovery, `arduino:avr` compile, `.elf` SHA-256 freshness / `STALE_ELF` rejection, `memory_report` deltas, and `esp32:esp32` `BoardListAll` + `addr2line` symbolication (on `main` pushes & `workflow_dispatch`). |
| **Physical USB flashing & live serial hardware** | **Hardware-Preview / Community-Tested** | Real-world USB flashing, `serial_monitor_start`/`read`/`write`, USB-CDC port re-enumeration, DTR/RTS modem resets (`serial_monitor_reset`), and competing OS lock behavior (`WinError 5` / `EACCES`) are tested via deterministic mock transports in CI; feedback from real boards is welcome via GitHub Issues. |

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
# (covers metadata, AVR compile, .elf freshness / STALE_ELF, memory_report delta,
#  and ESP32 addr2line symbolication when esp32:esp32 is installed locally)
go test -tags=integration -v -count=1 ./internal/arduino ./internal/service

# Rebuild the embedded Workbench UI (only when editing ui/workbench/)
cd ui/workbench && npm ci && npm run typecheck && npm test && npm run build

# Generate Scoop, Homebrew, and Winget v1.6.0 manifests from checksums.txt
go run ./scripts/gen-manifests \
  --version v2.0.0 \
  --checksums dist/checksums.txt \
  --out dist/manifests \
  --repo leonardodslourenco/arduino-mcp \
  --winget-id LeonardoLourenco.ArduinoMCP
```

**Optional Git hooks:** Enable the pure-POSIX hooks in [`.githooks/`](.githooks/) (blocks direct commits/pushes to `main`/`master`, `.env*` secrets except `.env.example`, and runs `gitleaks` when installed; set `REQUIRE_GITLEAKS=1` to require it):

```bash
git config core.hooksPath .githooks
```

---

## License

Released under the [MIT License](LICENSE) — Copyright (c) 2026 Leonardo Lourenço.
