# arduino-mcp

A lightweight, pure-Go **MCP stdio server**, embedded diagnostics engine, and **Google Antigravity plugin** for `arduino-cli` v1 (Arduino AVR, ESP32/ESP8266 Xtensa & RISC-V).

## Capabilities

1. **Safe `arduino-cli` Adapter & Fresh `.elf` Resolver:** Direct `exec.CommandContext` execution (zero shell interpolation), strict FQBN/port/hex validation, workspace confinement (including symlink/junction rejection), and `.arduino-mcp-manifest.json` freshness verification to prevent decoding stale symbols.
2. **ESP32 / ESP8266 Crash & Backtrace Decoder:** Parses Xtensa Guru Meditation errors, RISC-V panic/stack dumps, ESP8266 `Exception (0..29)` dumps, watchdog/brownout banners, and truncated logs; discovers matching `addr2line` binaries under `Arduino15/packages/...` and enforces ELF freshness gates (`allow_stale_elf` opt-in override).
3. **Exclusive Serial Port Ownership FSM & Diagnostics:** Enforces `closed -> monitoring -> releasing -> uploading -> monitoring` per normalized port key, bounded memory ring buffer (`1 MiB` / `4,096` entries / `4 KiB` line cap), heuristics for boot loops, wrong baud rate, serial silence, and crash markers, plus non-destructive Windows `WinError 5` / `Access is denied` diagnostics.
4. **MCP Stdio Server, Flash/RAM Report & Antigravity Plugin:** Official `github.com/modelcontextprotocol/go-sdk` (`v1.x`) over stdio with boot-time `stdout` isolation, build-to-build Flash/RAM delta tracking (`.arduino-mcp-memory.json`), and a self-contained plugin bundle in `plugins/arduino-mcp/`.

## Quick Demo (Stdio JSON-RPC)

Real JSON-RPC exchange captured from the compiled `arduino-mcp.exe` binary (`stdout` carries strictly JSON-RPC frames; structured `slog` logs go exclusively to `stderr`):

```json
// -> stdin (initialize)
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"demo-client","version":"1.0.0"}}}

// <- stdout
{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"logging":{},"tools":{"listChanged":true}},"protocolVersion":"2025-03-26","serverInfo":{"name":"arduino-mcp","title":"Arduino MCP","version":"0.1.0"}}}

// -> stdin (tools/call: serial_diagnose with invalid port)
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"serial_diagnose","arguments":{"port":"INVALID"}}}

// <- stdout (structured DoctorError)
{"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":"{\"code\":\"VALIDATION_ERROR\",\"message\":\"invalid Windows serial port \\\"INVALID\\\"\",\"hint\":\"Windows serial ports must match COM1..COM999 or \\\\\\\\.\\\\COM1..\\\\\\\\.\\\\COM999.\"}"}],"isError":true}}

// <- stderr (isolated structured slog JSON)
{"time":"2026-12-23T20:33:40.6207822Z","level":"INFO","msg":"starting arduino-mcp stdio server","version":"0.1.0","workspace":"C:\\workspace\\arduino-mcp","cli_binary":"arduino-cli","extra_build_roots":0}
```

## Architecture

`arduino-mcp` follows a strict 4-layer acyclic dependency DAG (`CGO_ENABLED=0` across Windows, Linux, and macOS):

```text
Layer 4: cmd/arduino-mcp -> internal/mcpserver
Layer 3: internal/service
Layer 2: internal/arduino, internal/artifacts, internal/crash, internal/serialmon, internal/memreport
Layer 1: internal/domain, internal/fsguard, internal/execx
```

- **Layer 1 (`domain`, `fsguard`, `execx`):** Shared error taxonomy, clock interface, strict FQBN/port/hex validators, workspace and read-only root confinement, and bounded subprocess runner with OS child-tree cleanup.
- **Layer 2 (`arduino`, `artifacts`, `crash`, `serialmon`, `memreport`):** Independent domain subsystems for `arduino-cli` v1 JSON adaptation, ELF freshness manifests, ESP32/ESP8266 crash parsing and `addr2line` decoding, exclusive serial port ownership FSM with bounded ring buffer and heuristics, and Flash/RAM usage reporting.
- **Layer 3 (`service`):** Single application facade composing all subsystems for the 10 MCP tools with upfront input and confinement validation.
- **Layer 4 (`mcpserver`, `cmd/arduino-mcp`):** Official `github.com/modelcontextprotocol/go-sdk` (`v1.x`) stdio transport with boot-time `stdout` isolation and graceful `CloseAll` shutdown.

## MCP Tools (10)

| Tool | Purpose |
| :--- | :--- |
| `doctor_environment_check` | Checks `arduino-cli` version, `config dump` data dir, workspace root, extra build roots, and `Arduino15/packages` toolchains. |
| `board_list` | Lists detected boards enriched with active serial monitor session states. |
| `sketch_compile` | Compiles a sketch into a workspace-confined build dir, persists the `.elf` freshness manifest, and produces a Flash/RAM memory report. |
| `sketch_upload` | Uploads firmware coordinated through `PortCoordinator.WithUploadLock` (`resume_monitor: true` by default, USB-CDC port migration aware). |
| `serial_monitor_start` | Starts an exclusive monitored serial session (default `115200` baud). |
| `serial_monitor_read` | Reads bounded log entries with monotonic sequence cursors and truncation metadata. |
| `serial_monitor_stop` | Stops an active monitor session (idempotent on closed ports). |
| `serial_diagnose` | Runs boot-loop, wrong-baud, silence, and crash-marker heuristics on a port. |
| `crash_decode` | Decodes a raw `crash_log` or captured monitored serial buffer using freshness-gated `addr2line`. |
| `memory_report` | Reads cached `<build_path>/.arduino-mcp-memory.json` snapshots or triggers a fresh compile + measurement. |

## Prerequisites

- **Go `1.25+`** (`go.mod` specifies `go 1.25.0`; tested with Go `1.27.5 windows/amd64` and `CGO_ENABLED=0`)
- **Optional (hardware usage):** `arduino-cli` v1.x on `PATH` and matching board cores installed for `addr2line` symbolication. All unit and component tests run deterministically offline without physical hardware.

## Build, Install & Verify

```powershell
# Install onto PATH
go install ./cmd/arduino-mcp

# Standalone zero-CGO build (Windows)
$env:CGO_ENABLED = "0"
go build -o .\bin\arduino-mcp.exe .\cmd\arduino-mcp

# Cross-compile check (Linux amd64)
$env:GOOS = "linux"; $env:GOARCH = "amd64"; $env:CGO_ENABLED = "0"
go build ./...
```

```bash
# Formatting, static analysis & full offline test suite
gofmt -l .
go vet ./...
go vet -tags=integration ./...
go test -count=1 ./...
```

## Configuration (Environment Variables)

See [`.env.example`](.env.example) for a template listing all supported environment variables and defaults:

| Variable | Default | Description |
| :--- | :--- | :--- |
| `ARDUINO_MCP_WORKSPACE` | Current working directory | Workspace root confining sketches, build directories, manifests, and memory snapshots. |
| `ARDUINO_MCP_EXTRA_BUILD_ROOTS` | *(empty)* | Optional OS path-list separated (`;` Windows, `:` Unix) read-only external build roots. |
| `ARDUINO_MCP_CLI_PATH` | `arduino-cli` | Path or command name for the `arduino-cli` v1 executable. |
| `ARDUINO_MCP_LOG_LEVEL` | `info` | Structured JSON log level written strictly to `stderr` (`debug`, `info`, `warn`, `error`). |
| `ARDUINO_MCP_MEM_WARN_PCT` | `80` | Flash/RAM utilization warning threshold `(0, 100]`. |
| `ARDUINO_MCP_MEM_CRITICAL_PCT` | `90` | Flash/RAM utilization critical threshold `(0, 100]`. |

Managed builds default to `<workspace>/.arduino-mcp/build/<sketch-hash>` (ignored in `.gitignore`).

## Antigravity Plugin Bundle

The plugin lives at [`plugins/arduino-mcp/`](plugins/arduino-mcp/) and launches `arduino-mcp` directly from `PATH`:

- `plugin.json` — Strict top-level manifest metadata (`displayName`, `logo`, `suggestedPrompts`).
- `mcp_config.json` — Stdio server config keyed as `arduino-mcp`.
- `skills/` — `arduino-triage`, `esp-crash-decode`, and `serial-port-recovery`.
- `rules/AGENTS.md` — Non-destructive serial, upload coordination, and ELF freshness rules.

Validate the plugin bundle (when `agy` CLI is installed):

```bash
agy plugin validate --strict ./plugins/arduino-mcp
```

## Security & Operational Guarantees

- **Zero shell execution:** Subprocesses run exclusively via `exec.CommandContext` with explicit argument slices.
- **Strict workspace confinement:** Rejects `..`, NUL bytes, UNC/device paths, and symlink/junction escapes; `addr2line` lookups are confined separately under `<ArduinoDataDir>/packages/`.
- **Strict MCP `stdout` isolation:** Original `os.Stdout` is captured at boot for JSON-RPC frames only; `os.Stdout`, `log`, and `slog` are immediately routed to `stderr`.
- **Bounded memory & graceful shutdown:** Fixed-size serial ring buffers, capped subprocess capture buffers (`LimitedBuffer`), `64 MiB` ELF hashing cap, `<= 64` `addr2line` addresses per batch, and `PortCoordinator.CloseAll` on `SIGINT`/`SIGTERM`/stdin EOF.
- **Non-destructive serial diagnostics:** Never kills external OS processes holding a COM/serial port.
