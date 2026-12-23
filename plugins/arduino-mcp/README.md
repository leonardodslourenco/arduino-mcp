# Arduino MCP Plugin

Antigravity plugin bundling the `arduino-mcp` stdio MCP server, operational skills, and safety rules for Arduino build triage, Flash/RAM reporting, exclusive serial port monitoring, and ESP32/ESP8266 crash decoding.

## Prerequisites

- Go `1.25+` (to build/install from source)
- `arduino-cli` v1.x installed and on `PATH` (or configured via `ARDUINO_MCP_CLI_PATH`)
- Matching board cores installed (e.g., `arduino-cli core install esp32:esp32`, `esp8266:esp8266`) for `addr2line` crash symbolication

## Install the Binary onto `PATH`

From the repository root:

```bash
go install ./cmd/arduino-mcp
```

Or build a standalone `CGO_ENABLED=0` binary and place it on your `PATH`:

```bash
CGO_ENABLED=0 go build -o ./bin/arduino-mcp ./cmd/arduino-mcp
```

On Windows:

```powershell
$env:CGO_ENABLED = "0"
go build -o .\bin\arduino-mcp.exe .\cmd\arduino-mcp
```

## Configuration (Environment Variables)

| Variable | Default | Description |
| :--- | :--- | :--- |
| `ARDUINO_MCP_WORKSPACE` | Current working directory | Workspace root confining sketches, builds, manifests, and memory snapshots. |
| `ARDUINO_MCP_EXTRA_BUILD_ROOTS` | *(empty)* | Optional OS path-list separated (`;` Windows, `:` Unix) read-only external build directories. |
| `ARDUINO_MCP_CLI_PATH` | `arduino-cli` | Path or command name for the `arduino-cli` v1 executable. |
| `ARDUINO_MCP_LOG_LEVEL` | `info` | Structured JSON log level on `stderr` (`debug`, `info`, `warn`, `error`). |
| `ARDUINO_MCP_MEM_WARN_PCT` | `80` | Flash/RAM utilization warning threshold percentage `(0, 100]`. |
| `ARDUINO_MCP_MEM_CRITICAL_PCT` | `90` | Flash/RAM utilization critical threshold percentage `(0, 100]`. |

## Validate the Plugin Bundle

When the Antigravity CLI (`agy`) is installed:

```bash
agy plugin validate --strict ./plugins/arduino-mcp
```

## Included Tools

- `doctor_environment_check`
- `board_list`
- `sketch_compile`
- `sketch_upload`
- `serial_monitor_start`
- `serial_monitor_read`
- `serial_monitor_stop`
- `serial_diagnose`
- `crash_decode`
- `memory_report`
