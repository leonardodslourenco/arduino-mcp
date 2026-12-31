<div align="center">

<img src="assets/logo.svg" alt="Arduino MCP logo" width="48" height="48" />

# Arduino MCP Plugin

Antigravity plugin bundling the `arduino-mcp` stdio MCP server (`v2.0.0`), the embedded Arduino Workbench UI (`open_workbench`), operational skills, and safety rules.

See the main [repository README](../../README.md) for architecture, workflows, security guarantees, and full technical reference.

</div>

---

## Quick Setup

### Prerequisites

- `arduino-cli` v1.x installed (auto-discovered from `PATH`, bundled Arduino IDE 2, or standard user bin directories — or set via `ARDUINO_MCP_CLI_PATH`).
- Matching board cores (e.g. `arduino-cli core install esp32:esp32`, `esp8266:esp8266`) for compiling and `addr2line` crash symbolication.
- Go `1.25+` *(only if building/installing from source)*.

### 1. Install the Binary onto `PATH`

Download the pre-built archive and verify `checksums.txt` from [GitHub Releases](https://github.com/leonardodslourenco/arduino-mcp/releases), or use a package manager manifest attached to each release:

- **Scoop (Windows):** `scoop install ./arduino-mcp.json` *(or from your bucket using the release asset)*
- **Homebrew (macOS / Linux):** `brew install ./arduino-mcp.rb` *(or from your tap using the release asset)*
- **Winget (Windows):** manifests (`LeonardoLourenco.ArduinoMCP*.yaml`, Schema `1.6.0`) are attached to every GitHub Release
- **Go install:**

```bash
go install github.com/leonardodslourenco/arduino-mcp/cmd/arduino-mcp@latest
```

> **macOS Gatekeeper:** Pre-built macOS binaries are currently unsigned. After downloading and verifying `checksums.txt`, clear the quarantine attribute before running:
>
> ```bash
> xattr -d com.apple.quarantine ./arduino-mcp
> ```

<details>
<summary><strong>Build from source (<code>CGO_ENABLED=0</code>, ~10.1 MiB stripped on <code>windows/amd64</code>)</strong></summary>

**Linux / macOS:**

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/arduino-mcp ./cmd/arduino-mcp
```

**Windows (PowerShell):**

```powershell
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w" -o .\bin\arduino-mcp.exe .\cmd\arduino-mcp
```

</details>

### 2. Verify & Connect

```bash
arduino-mcp doctor
arduino-mcp init --client antigravity
```

### 3. Validate the Plugin Bundle

When the Antigravity CLI (`agy`) is installed:

```bash
agy plugin validate --strict ./plugins/arduino-mcp
```

---

## What's Included

- **Server config:** [`mcp_config.json`](mcp_config.json) (launches `arduino-mcp` over stdio from `PATH`).
- **Rules:** [`rules/AGENTS.md`](rules/AGENTS.md) — non-destructive serial, upload coordination, ELF freshness, and Workbench UI rules.
- **Skills (`skills/`):** `arduino-triage`, `esp-crash-decode`, `serial-port-recovery`.
- **Embedded Workbench UI:** `ui://arduino-mcp/workbench.html` rendered via `open_workbench` with strict local-only CSP.

### MCP Tools (22)

| Area | Tools |
| :--- | :--- |
| **Diagnostics & Discovery** | `doctor_environment_check`, `board_list`, `board_listall`, `board_details`, `memory_report` |
| **Cores & Libraries** | `core_list`, `core_install`, `lib_list`, `lib_search`, `lib_install` |
| **Build & Upload** | `sketch_compile`, `sketch_upload` |
| **Serial Monitor** | `serial_monitor_start`, `serial_monitor_read`, `serial_monitor_write`, `serial_monitor_reset`, `serial_monitor_stop` |
| **Triage & Crashes** | `serial_diagnose`, `crash_decode` |
| **Workbench UI** | `open_workbench`, `workbench_refresh` *(app-only)*, `workbench_demo_data` *(app-only)* |

### Security & Prompt-Injection Framing

- **Dual-channel untrusted output framing:** Outputs originating from external sources (`serial_monitor_read`, `serial_diagnose`, `sketch_compile`, `sketch_upload`, `crash_decode`, `lib_search`, `open_workbench`, `workbench_refresh`) are wrapped with per-call random nonce delimiters and stripped of Unicode BiDi control characters so embedded text is treated strictly as data.
- **Guarded package management:** `core_install` and `lib_install` disallow `--additional-urls`, `--git-url`, and `--zip-path`, validate strict `packager:arch[@version]` / `Name[@version]` specs, serialize installs behind an internal package lock, and force `ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL=false`.
- **Local-only Workbench UI:** The embedded MCP Apps resource enforces a strict CSP with no external network requests and validates optional `ARDUINO_MCP_APP_HTML` overrides against symlink/reparse, device path, and size checks (`<= 10 MiB`).

### Verification Tests

- **Offline unit suite (default):** `go test -count=1 ./...`
- **Real `arduino-cli` integration suite:** `go test -tags=integration -v -count=1 ./internal/arduino ./internal/service` *(requires `arduino-cli` on `PATH`; AVR/ESP32 subtests auto-skip when their respective cores are not installed locally).*

---

## Configuration

| Variable | Default | Description |
| :--- | :--- | :--- |
| `ARDUINO_MCP_WORKSPACE` | MCP `roots/list` or `cwd` | Workspace root(s) confining sketches, builds, manifests, and memory snapshots (`;` Windows, `:` Unix). Pins roots when set. |
| `ARDUINO_MCP_EXTRA_BUILD_ROOTS` | *(empty)* | Read-only external build roots (`;` Windows, `:` Unix). |
| `ARDUINO_MCP_CLI_PATH` | *(auto-discovered)* | Explicit path or command name for `arduino-cli` v1. |
| `ARDUINO_MCP_LOG_LEVEL` | `info` | Structured JSON log level on `stderr` (`debug`, `info`, `warn`, `error`). |
| `ARDUINO_MCP_MEM_WARN_PCT` | `80` | Flash/RAM utilization warning threshold `(0, 100]`. |
| `ARDUINO_MCP_MEM_CRITICAL_PCT` | `90` | Flash/RAM utilization critical threshold `(0, 100]`. |
| `ARDUINO_MCP_APP_HTML` | *(embedded bundle)* | Optional local override HTML file for the Workbench UI (regular UTF-8 `.html`/`.htm` `<= 10 MiB`). |
