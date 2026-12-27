# Arduino MCP Plugin

Antigravity plugin bundling the `arduino-mcp` stdio MCP server (`v1.2.0`), operational skills, and safety rules for Arduino build triage, Flash/RAM reporting, exclusive bidirectional serial port monitoring, and ESP32/ESP8266 crash decoding.

## Prerequisites

- `arduino-cli` v1.x installed (auto-discovered from `PATH`, bundled Arduino IDE 2, or standard user bin directories — or set explicitly via `ARDUINO_MCP_CLI_PATH`)
- Matching board cores installed (e.g., `arduino-cli core install esp32:esp32`, `esp8266:esp8266`) for compilation and `addr2line` crash symbolication
- Go `1.25+` *(only if building/installing from source)*

## Install the Binary onto `PATH`

**Pre-built binary:** Download the archive for your OS/architecture and verify `checksums.txt` from [GitHub Releases](https://github.com/leonardodslourenco/arduino-mcp/releases), then place `arduino-mcp` on `PATH`.

**Via Go:**

```bash
go install ./cmd/arduino-mcp
```

Or build a standalone `CGO_ENABLED=0` binary (~9.3 MiB stripped on `windows/amd64`) and place it on your `PATH`:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ./bin/arduino-mcp ./cmd/arduino-mcp
```

On Windows:

```powershell
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags="-s -w" -o .\bin\arduino-mcp.exe .\cmd\arduino-mcp
```

## Configuration (Environment Variables)

| Variable | Default | Description |
| :--- | :--- | :--- |
| `ARDUINO_MCP_WORKSPACE` | MCP `roots/list` or `cwd` | One or more workspace roots confining sketches, builds, manifests, and memory snapshots (`;` Windows, `:` Unix). Pins roots and disables MCP `roots/list` updates when set. |
| `ARDUINO_MCP_EXTRA_BUILD_ROOTS` | *(empty)* | Optional OS path-list separated (`;` Windows, `:` Unix) read-only external build directories. |
| `ARDUINO_MCP_CLI_PATH` | *(auto-discovered)* | Optional explicit path or command name for `arduino-cli` v1. When unset, safely auto-discovers via `PATH` → Arduino IDE 2 → user bin directories. |
| `ARDUINO_MCP_LOG_LEVEL` | `info` | Structured JSON log level on `stderr` (`debug`, `info`, `warn`, `error`). |
| `ARDUINO_MCP_MEM_WARN_PCT` | `80` | Flash/RAM utilization warning threshold percentage `(0, 100]`. |
| `ARDUINO_MCP_MEM_CRITICAL_PCT` | `90` | Flash/RAM utilization critical threshold percentage `(0, 100]`. |

## Validate the Plugin Bundle

When the Antigravity CLI (`agy`) is installed:

```bash
agy plugin validate --strict ./plugins/arduino-mcp
```

## Included Tools (12)

- `doctor_environment_check`
- `board_list`
- `sketch_compile`
- `sketch_upload`
- `serial_monitor_start`
- `serial_monitor_read`
- `serial_monitor_write`
- `serial_monitor_reset`
- `serial_monitor_stop`
- `serial_diagnose`
- `crash_decode`
- `memory_report`
