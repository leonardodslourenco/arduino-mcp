package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/service"
)

type stubDoctorRunner struct {
	envOut   *service.EnvironmentCheckOutput
	envErr   error
	boardOut *service.BoardListOutput
	boardErr error
}

func (s *stubDoctorRunner) DoctorEnvironmentCheck(context.Context, service.EnvironmentCheckInput) (*service.EnvironmentCheckOutput, error) {
	return s.envOut, s.envErr
}

func (s *stubDoctorRunner) BoardList(context.Context, service.BoardListInput) (*service.BoardListOutput, error) {
	return s.boardOut, s.boardErr
}

type testDirInfo struct {
	mode fs.FileMode
}

func (d testDirInfo) Name() string       { return "dir" }
func (d testDirInfo) Size() int64        { return 0 }
func (d testDirInfo) Mode() fs.FileMode  { return d.mode }
func (d testDirInfo) ModTime() time.Time { return time.Time{} }
func (d testDirInfo) IsDir() bool        { return d.mode.IsDir() }
func (d testDirInfo) Sys() any           { return nil }

func TestDispatch_HelpVersionAndErrors(t *testing.T) {
	t.Run("version flags and subcommand exit 0", func(t *testing.T) {
		for _, args := range [][]string{{"--version"}, {"-v"}, {"version"}} {
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr, cliDeps{version: "1.2.3"})
			if code != 0 {
				t.Fatalf("dispatch(%v) code = %d, want 0 (stderr=%q)", args, code, stderr.String())
			}
			if strings.TrimSpace(stdout.String()) != "arduino-mcp 1.2.3" {
				t.Fatalf("dispatch(%v) stdout = %q, want %q", args, stdout.String(), "arduino-mcp 1.2.3")
			}
			if stderr.Len() != 0 {
				t.Fatalf("dispatch(%v) unexpected stderr = %q", args, stderr.String())
			}
		}
	})

	t.Run("version rejects extra args", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"version", "extra"}, &stdout, &stderr, cliDeps{version: "1.2.3"})
		if code != 2 {
			t.Fatalf("code = %d, want 2", code)
		}
	})

	t.Run("help flags and subcommand exit 0", func(t *testing.T) {
		for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr, cliDeps{version: "1.2.3"})
			if code != 0 {
				t.Fatalf("dispatch(%v) code = %d, want 0", args, code)
			}
			out := stdout.String()
			for _, want := range []string{"serve", "doctor", "init", "version", "ARDUINO_MCP_WORKSPACE", "ARDUINO_MCP_CLI_PATH"} {
				if !strings.Contains(out, want) {
					t.Errorf("help output missing %q: %s", want, out)
				}
			}
		}
	})

	t.Run("subcommand --help and -h write usage to stdout and exit 0", func(t *testing.T) {
		for _, args := range [][]string{
			{"serve", "--help"},
			{"serve", "-h"},
			{"doctor", "--help"},
			{"doctor", "-h"},
			{"init", "--help"},
			{"init", "-h"},
		} {
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr, cliDeps{version: "1.2.3"})
			if code != 0 {
				t.Fatalf("dispatch(%v) code = %d, want 0 (stderr=%q)", args, code, stderr.String())
			}
			if !strings.Contains(stdout.String(), "Usage:") {
				t.Errorf("dispatch(%v) stdout missing Usage: %q", args, stdout.String())
			}
			if stderr.Len() != 0 {
				t.Errorf("dispatch(%v) unexpected stderr = %q", args, stderr.String())
			}
		}
	})

	t.Run("serve rejects extra args", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"serve", "bogus"}, &stdout, &stderr, cliDeps{version: "1.2.3"})
		if code != 2 {
			t.Fatalf("serve extra args code = %d, want 2", code)
		}
	})

	t.Run("unknown subcommand and flags exit 2 with help hint", func(t *testing.T) {
		for _, args := range [][]string{{"unknown"}, {"--bogus"}, {"-z"}} {
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr, cliDeps{version: "1.2.3"})
			if code != 2 {
				t.Fatalf("dispatch(%v) code = %d, want 2", args, code)
			}
			if stdout.Len() != 0 {
				t.Errorf("dispatch(%v) wrote to stdout: %q", args, stdout.String())
			}
			if !strings.Contains(stderr.String(), "--help") {
				t.Errorf("dispatch(%v) stderr missing --help hint: %q", args, stderr.String())
			}
		}
	})

	t.Run("no args and serve invoke serveFn", func(t *testing.T) {
		for _, args := range [][]string{{}, {"serve"}} {
			called := false
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr, cliDeps{
				version: "1.2.3",
				serveFn: func(wsFlags []string) error {
					called = true
					if len(wsFlags) != 0 {
						t.Errorf("dispatch(%v) wsFlags = %v, want empty", args, wsFlags)
					}
					return nil
				},
			})
			if code != 0 || !called {
				t.Fatalf("dispatch(%v) code=%d called=%v, want 0/true", args, code, called)
			}
		}
	})

	t.Run("default stdio and serve accept repeatable --workspace flags", func(t *testing.T) {
		cases := [][]string{
			{"--workspace", "/a", "--workspace=/b"},
			{"-workspace", "/a", "-workspace=/b"},
			{"serve", "--workspace", "/a", "--workspace", "/b"},
		}
		for _, args := range cases {
			var got []string
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr, cliDeps{
				version: "1.2.3",
				serveFn: func(wsFlags []string) error {
					got = wsFlags
					return nil
				},
			})
			if code != 0 {
				t.Fatalf("dispatch(%v) code = %d, stderr=%q", args, code, stderr.String())
			}
			if strings.Join(got, "|") != "/a|/b" {
				t.Fatalf("dispatch(%v) wsFlags = %v, want [/a /b]", args, got)
			}
		}
	})

	t.Run("serve and default stdio reject empty --workspace, unknown flags, and extra args with exit 2", func(t *testing.T) {
		cases := [][]string{
			{"--workspace", ""},
			{"--workspace", "   "},
			{"--workspace="},
			{"--workspace", "/a", "--unknown"},
			{"--workspace", "/a", "extra"},
			{"serve", "--workspace", ""},
			{"serve", "--bogus"},
			{"serve", "--workspace", "/a", "extra"},
		}
		for _, args := range cases {
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr, cliDeps{version: "1.2.3"})
			if code != 2 {
				t.Fatalf("dispatch(%v) code = %d, want 2 (stderr=%q)", args, code, stderr.String())
			}
		}
	})
}

func TestDoctorCommand_TextAndJSON(t *testing.T) {
	ws := t.TempDir()
	okEnv := &service.EnvironmentCheckOutput{
		OK:                 true,
		CLIBinary:          "/opt/bin/arduino-cli",
		CLIDiscoverySource: "arduino_ide",
		CLIVersion:         "1.6.1",
		DataDir:            "/home/dev/.arduino15",
		WorkspaceRoot:      ws,
		InstalledCores: []arduino.InstalledCore{
			{ID: "arduino:avr", Name: "Arduino AVR Boards", InstalledVersion: "1.8.6"},
		},
		ToolchainProbes: []service.ToolchainProbe{
			{Arch: domain.ArchESP32Xtensa, Found: true, Status: "found", Addr2LinePath: "/tools/xtensa-addr2line", Version: "12.2.0"},
			{Arch: domain.ArchESP32RISCV, Found: false, Status: "not_installed", Hint: "Install esp32 core."},
			{Arch: domain.ArchESP8266Xtensa, Found: false, Status: "error", Error: "permission denied"},
		},
	}
	ports := &service.BoardListOutput{
		Ports: []service.EnrichedPort{
			{
				Address:        "COM5",
				ProtocolLabel:  "Serial Port (USB)",
				MatchingBoards: []arduino.MatchingBoard{{Name: "ESP32S3 Dev Module", FQBN: "esp32:esp32:esp32s3"}},
			},
		},
	}

	t.Run("text mode prints checklist and exits 0 when OK", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"doctor"}, &stdout, &stderr, cliDeps{
			getenv: func(string) string { return "" },
			getwd:  func() (string, error) { return ws, nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "/opt/bin/arduino-cli", Source: arduino.CLISourceArduinoIDE}
			},
			buildDoctor: func(config) (doctorRunner, func(), error) {
				return &stubDoctorRunner{envOut: okEnv, boardOut: ports}, func() {}, nil
			},
		})
		if code != 0 {
			t.Fatalf("doctor code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
		out := stdout.String()
		for _, want := range []string{
			"/opt/bin/arduino-cli",
			"arduino_ide",
			"1.6.1",
			"arduino:avr",
			"COM5",
			"[OK]",
			"[INFO]",
			"Install esp32 core.",
			"[FAIL]",
			"permission denied",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("doctor text output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("json mode includes env, ports, and board_list_error gracefully", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"doctor", "--json"}, &stdout, &stderr, cliDeps{
			getenv: func(string) string { return "" },
			getwd:  func() (string, error) { return ws, nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "arduino-cli", Source: arduino.CLISourceDefault}
			},
			buildDoctor: func(config) (doctorRunner, func(), error) {
				return &stubDoctorRunner{
					envOut:   okEnv,
					boardErr: errors.New("board list unavailable"),
				}, func() {}, nil
			},
		})
		if code != 0 {
			t.Fatalf("doctor --json code = %d, want 0", code)
		}
		var rep doctorReport
		if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
			t.Fatalf("invalid JSON output: %v\n%s", err, stdout.String())
		}
		if !rep.OK || rep.CLIDiscoverySource != "arduino_ide" || rep.BoardListError != "board list unavailable" || len(rep.Ports) != 0 {
			t.Fatalf("unexpected doctorReport: %+v", rep)
		}
	})

	t.Run("exits 1 when envOut.OK is false", func(t *testing.T) {
		failEnv := &service.EnvironmentCheckOutput{
			OK:            false,
			CLIBinary:     "arduino-cli",
			WorkspaceRoot: ws,
			Issues:        []string{"arduino-cli version check failed: not found"},
		}
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"doctor"}, &stdout, &stderr, cliDeps{
			getenv: func(string) string { return "" },
			getwd:  func() (string, error) { return ws, nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "arduino-cli", Source: arduino.CLISourceDefault}
			},
			buildDoctor: func(config) (doctorRunner, func(), error) {
				return &stubDoctorRunner{envOut: failEnv, boardErr: errors.New("missing cli")}, func() {}, nil
			},
		})
		if code != 1 {
			t.Fatalf("doctor failing code = %d, want 1", code)
		}
		if !strings.Contains(stdout.String(), "arduino-cli version check failed") {
			t.Errorf("expected issue in stdout: %s", stdout.String())
		}
	})

	t.Run("missing workspace dir reports cleanly with exit 1", func(t *testing.T) {
		missingWS := filepath.Join(ws, "does-not-exist")
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"doctor"}, &stdout, &stderr, cliDeps{
			getenv: func(k string) string {
				if k == "ARDUINO_MCP_WORKSPACE" {
					return missingWS
				}
				return ""
			},
			getwd: func() (string, error) { return ws, nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "arduino-cli", Source: arduino.CLISourceDefault}
			},
		})
		if code != 1 {
			t.Fatalf("missing workspace code = %d, want 1", code)
		}
		if stderr.Len() == 0 {
			t.Errorf("expected clean error message on stderr")
		}
	})

	t.Run("rejects unknown flag and extra args with exit 2", func(t *testing.T) {
		for _, args := range [][]string{{"doctor", "--bogus"}, {"doctor", "extra"}, {"doctor", "--workspace", ""}, {"doctor", "--workspace", "  "}} {
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr, cliDeps{})
			if code != 2 {
				t.Fatalf("dispatch(%v) code = %d, want 2", args, code)
			}
		}
	})

	t.Run("multi-root doctor --json and text output show workspace_roots and workspace_source", func(t *testing.T) {
		ws1 := t.TempDir()
		ws2 := t.TempDir()
		var gotCfg config
		multiEnv := &service.EnvironmentCheckOutput{
			OK:              true,
			CLIBinary:       "arduino-cli",
			CLIVersion:      "1.6.1",
			WorkspaceRoot:   ws1,
			WorkspaceRoots:  []string{ws1, ws2},
			WorkspaceSource: "flag",
		}

		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"doctor", "--json", "--workspace", ws1, "--workspace", ws2}, &stdout, &stderr, cliDeps{
			getenv: func(k string) string {
				if k == "ARDUINO_MCP_WORKSPACE" {
					return filepath.Join(ws1, "env-ignored")
				}
				return ""
			},
			getwd: func() (string, error) { return ws1, nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "arduino-cli", Source: arduino.CLISourceDefault}
			},
			buildDoctor: func(cfg config) (doctorRunner, func(), error) {
				gotCfg = cfg
				return &stubDoctorRunner{envOut: multiEnv}, func() {}, nil
			},
		})
		if code != 0 {
			t.Fatalf("doctor multi-root json code = %d, stderr=%q", code, stderr.String())
		}
		if gotCfg.WorkspaceSource != "flag" || !gotCfg.WorkspacePinned || len(gotCfg.Workspaces) != 2 || gotCfg.Workspaces[0] != ws1 || gotCfg.Workspaces[1] != ws2 {
			t.Fatalf("unexpected gotCfg: %+v", gotCfg)
		}
		var rep doctorReport
		if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if rep.WorkspaceSource != "flag" || len(rep.WorkspaceRoots) != 2 || rep.WorkspaceRoots[0] != ws1 || rep.WorkspaceRoots[1] != ws2 {
			t.Fatalf("unexpected doctorReport: %+v", rep)
		}

		stdout.Reset()
		stderr.Reset()
		code = dispatch([]string{"doctor", "--workspace", ws1, "--workspace", ws2}, &stdout, &stderr, cliDeps{
			getenv: func(string) string { return "" },
			getwd:  func() (string, error) { return ws1, nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "arduino-cli", Source: arduino.CLISourceDefault}
			},
			buildDoctor: func(cfg config) (doctorRunner, func(), error) {
				return &stubDoctorRunner{envOut: multiEnv}, func() {}, nil
			},
		})
		if code != 0 {
			t.Fatalf("doctor multi-root text code = %d, stderr=%q", code, stderr.String())
		}
		out := stdout.String()
		if !strings.Contains(out, "(source: flag)") || !strings.Contains(out, ws2) {
			t.Fatalf("text output missing workspace source or second root:\n%s", out)
		}
	})
}

func TestInitCommand_DryRunAndWriteAtomicMerge(t *testing.T) {
	t.Run("rejects unknown client, write with generic, and extra args", func(t *testing.T) {
		for _, args := range [][]string{
			{"init", "--client", "vscode"},
			{"init", "--write"},
			{"init", "--client", "generic", "--write"},
			{"init", "extra"},
			{"init", "--bogus"},
		} {
			var stdout, stderr bytes.Buffer
			code := dispatch(args, &stdout, &stderr, cliDeps{})
			if code != 2 {
				t.Fatalf("dispatch(%v) code = %d, want 2 (stderr=%q)", args, code, stderr.String())
			}
		}
	})

	t.Run("dry-run detects CLI and prefers workspace flag > env > default dir > cwd", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		arduinoDir := joinClientPath("windows", home, "Documents", "Arduino")
		flagWS := t.TempDir()

		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"init", "--client", "antigravity"}, &stdout, &stderr, cliDeps{
			goos: "windows",
			getenv: func(string) string {
				return ""
			},
			getwd:      func() (string, error) { return cwd, nil },
			homeDir:    func() (string, error) { return home, nil },
			executable: func() (string, error) { return `C:\bin\arduino-mcp.exe`, nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: `C:\ide\arduino-cli.exe`, Source: arduino.CLISourceArduinoIDE}
			},
			statFn: func(p string) (os.FileInfo, error) {
				if p == arduinoDir {
					return testDirInfo{mode: fs.ModeDir | 0o755}, nil
				}
				return nil, os.ErrNotExist
			},
		})
		if code != 0 {
			t.Fatalf("init dry-run code = %d, stderr=%q", code, stderr.String())
		}
		out := stdout.String()
		if !strings.Contains(out, "mcp_config.json") {
			t.Errorf("expected target path hint in output: %s", out)
		}
		if !strings.Contains(out, `"ARDUINO_MCP_CLI_PATH": "C:\\ide\\arduino-cli.exe"`) {
			t.Errorf("expected discovered ARDUINO_MCP_CLI_PATH in snippet: %s", out)
		}
		if !strings.Contains(out, "Documents\\\\Arduino") {
			t.Errorf("expected ~/Documents/Arduino default workspace in snippet: %s", out)
		}

		// Explicit --workspace overrides ARDUINO_MCP_WORKSPACE and omits ARDUINO_MCP_CLI_PATH on default source.
		stdout.Reset()
		stderr.Reset()
		code = dispatch([]string{"init", "--workspace", flagWS}, &stdout, &stderr, cliDeps{
			goos: "linux",
			getenv: func(k string) string {
				if k == "ARDUINO_MCP_WORKSPACE" {
					return "/env/ws"
				}
				return ""
			},
			getwd:      func() (string, error) { return cwd, nil },
			homeDir:    func() (string, error) { return home, nil },
			executable: func() (string, error) { return "/usr/local/bin/arduino-mcp", nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "arduino-cli", Source: arduino.CLISourceDefault}
			},
		})
		if code != 0 {
			t.Fatalf("init explicit ws code = %d, stderr=%q", code, stderr.String())
		}
		if strings.Contains(stdout.String(), "ARDUINO_MCP_CLI_PATH") {
			t.Errorf("did not expect ARDUINO_MCP_CLI_PATH when discovery source is default: %s", stdout.String())
		}
		if !strings.Contains(stdout.String(), filepath.Base(flagWS)) {
			t.Errorf("expected flag workspace in snippet: %s", stdout.String())
		}
	})

	t.Run("write atomically merges preserving unrelated keys and sibling secrets without leaking them", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, ".cursor", "mcp.json")
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		const secret = "SUPER_SECRET_SIBLING_TOKEN_987654"
		existing := `{"otherTopLevel":{"flag":true,"count":42},"mcpServers":{"secret-server":{"command":"node","args":["srv.js"],"env":{"API_KEY":"` + secret + `"}}}}`
		if err := os.WriteFile(cfgPath, []byte(existing), 0o600); err != nil {
			t.Fatal(err)
		}

		ws := t.TempDir()
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"init", "--client", "cursor", "--workspace", ws, "--write"}, &stdout, &stderr, cliDeps{
			goos:       runtime.GOOS,
			getenv:     func(string) string { return "" },
			getwd:      func() (string, error) { return ws, nil },
			homeDir:    func() (string, error) { return home, nil },
			executable: func() (string, error) { return "/usr/local/bin/arduino-mcp", nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "/opt/arduino-cli", Source: arduino.CLISourceUserBin}
			},
		})
		if code != 0 {
			t.Fatalf("init --write code = %d, stderr=%q", code, stderr.String())
		}

		// MUST NOT leak sibling server name or secret to stdout or stderr!
		combined := stdout.String() + stderr.String()
		if strings.Contains(combined, secret) || strings.Contains(combined, "secret-server") {
			t.Fatalf("init --write leaked sibling server/secret in output: %s", combined)
		}
		if !strings.Contains(stdout.String(), cfgPath) {
			t.Errorf("expected confirmation to contain target path %q, got %q", cfgPath, stdout.String())
		}

		rawBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		var merged map[string]json.RawMessage
		if err := json.Unmarshal(rawBytes, &merged); err != nil {
			t.Fatalf("merged config is invalid JSON: %v", err)
		}
		var compactedTop bytes.Buffer
		if err := json.Compact(&compactedTop, merged["otherTopLevel"]); err != nil {
			t.Fatalf("json.Compact(otherTopLevel) failed: %v", err)
		}
		if compactedTop.String() != `{"flag":true,"count":42}` {
			t.Fatalf("unrelated top-level key was not preserved: %s", compactedTop.String())
		}
		var servers map[string]json.RawMessage
		if err := json.Unmarshal(merged["mcpServers"], &servers); err != nil {
			t.Fatal(err)
		}
		var compactedSibling bytes.Buffer
		if err := json.Compact(&compactedSibling, servers["secret-server"]); err != nil {
			t.Fatalf("json.Compact(secret-server) failed: %v", err)
		}
		wantSibling := `{"command":"node","args":["srv.js"],"env":{"API_KEY":"` + secret + `"}}`
		if compactedSibling.String() != wantSibling {
			t.Fatalf("sibling mcpServers entry mutated:\n got: %s\nwant: %s", compactedSibling.String(), wantSibling)
		}
		if !strings.Contains(string(servers["arduino-mcp"]), "/usr/local/bin/arduino-mcp") {
			t.Fatalf("arduino-mcp entry missing expected command: %s", string(servers["arduino-mcp"]))
		}
		if !strings.Contains(string(servers["arduino-mcp"]), "/opt/arduino-cli") {
			t.Fatalf("arduino-mcp entry missing ARDUINO_MCP_CLI_PATH: %s", string(servers["arduino-mcp"]))
		}
	})

	t.Run("write refuses malformed JSON without clobbering existing file", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		original := "{broken-json"
		if err := os.WriteFile(cfgPath, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}

		ws := t.TempDir()
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"init", "--client", "antigravity", "--workspace", ws, "--write"}, &stdout, &stderr, cliDeps{
			goos:       runtime.GOOS,
			getenv:     func(string) string { return "" },
			getwd:      func() (string, error) { return ws, nil },
			homeDir:    func() (string, error) { return home, nil },
			executable: func() (string, error) { return "/usr/local/bin/arduino-mcp", nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "arduino-cli", Source: arduino.CLISourceDefault}
			},
		})
		if code != 1 {
			t.Fatalf("malformed JSON code = %d, want 1", code)
		}
		after, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != original {
			t.Fatalf("existing malformed file was clobbered: got %q, want %q", string(after), original)
		}
	})

	t.Run("write refuses non-object mcpServers without clobbering", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		original := `{"mcpServers":["not-an-object"]}`
		if err := os.WriteFile(cfgPath, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}

		ws := t.TempDir()
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"init", "--client", "antigravity", "--workspace", ws, "--write"}, &stdout, &stderr, cliDeps{
			goos:       runtime.GOOS,
			getenv:     func(string) string { return "" },
			getwd:      func() (string, error) { return ws, nil },
			homeDir:    func() (string, error) { return home, nil },
			executable: func() (string, error) { return "/usr/local/bin/arduino-mcp", nil },
			discoverCLI: func(string) arduino.CLIDiscoveryResult {
				return arduino.CLIDiscoveryResult{Path: "arduino-cli", Source: arduino.CLISourceDefault}
			},
		})
		if code != 1 {
			t.Fatalf("non-object mcpServers code = %d, want 1", code)
		}
		after, _ := os.ReadFile(cfgPath)
		if string(after) != original {
			t.Fatalf("existing file was clobbered: %q", string(after))
		}
	})
}

func TestResolveClientConfigPath(t *testing.T) {
	cases := []struct {
		name   string
		client string
		goos   string
		env    map[string]string
		home   string
		want   string
		ok     bool
	}{
		{"antigravity linux", "antigravity", "linux", nil, "/home/dev", "/home/dev/.gemini/config/mcp_config.json", true},
		{"antigravity windows", "antigravity", "windows", nil, `C:\Users\dev`, `C:\Users\dev\.gemini\config\mcp_config.json`, true},
		{"cursor darwin", "cursor", "darwin", nil, "/Users/dev", "/Users/dev/.cursor/mcp.json", true},
		{"claude windows", "claude", "windows", map[string]string{"APPDATA": `C:\Users\dev\AppData\Roaming`}, `C:\Users\dev`, `C:\Users\dev\AppData\Roaming\Claude\claude_desktop_config.json`, true},
		{"claude windows missing APPDATA", "claude", "windows", map[string]string{}, `C:\Users\dev`, "", false},
		{"claude darwin", "claude", "darwin", nil, "/Users/dev", "/Users/dev/Library/Application Support/Claude/claude_desktop_config.json", true},
		{"claude linux", "claude", "linux", nil, "/home/dev", "/home/dev/.config/Claude/claude_desktop_config.json", true},
		{"generic", "generic", "linux", nil, "/home/dev", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveClientConfigPath(tc.client, tc.goos, func(k string) string { return tc.env[k] }, tc.home)
			if tc.ok && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("expected error, got %q", got)
			}
			if tc.ok && got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
