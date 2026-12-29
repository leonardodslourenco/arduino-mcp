package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/service"
)

type doctorRunner interface {
	DoctorEnvironmentCheck(ctx context.Context, in service.EnvironmentCheckInput) (*service.EnvironmentCheckOutput, error)
	BoardList(ctx context.Context, in service.BoardListInput) (*service.BoardListOutput, error)
}

type doctorReport struct {
	*service.EnvironmentCheckOutput
	Ports          []service.EnrichedPort `json:"ports"`
	BoardListError string                 `json:"board_list_error,omitempty"`
}

type mcpServerEntry struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env,omitempty"`
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSliceFlag) Set(val string) error {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return errors.New("value must not be empty")
	}
	*s = append(*s, trimmed)
	return nil
}

func isWorkspaceFlagArg(arg string) bool {
	return arg == "--workspace" || arg == "-workspace" ||
		strings.HasPrefix(arg, "--workspace=") || strings.HasPrefix(arg, "-workspace=")
}

func parseServeArgs(args []string, stderr io.Writer) ([]string, error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	var wsFlags stringSliceFlag
	fs.Var(&wsFlags, "workspace", "workspace root directory (repeatable)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "arduino-mcp serve: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return nil, errors.New("unexpected arguments")
	}
	return []string(wsFlags), nil
}

type cliDeps struct {
	version     string
	goos        string
	getenv      func(string) string
	getwd       func() (string, error)
	homeDir     func() (string, error)
	executable  func() (string, error)
	statFn      func(string) (os.FileInfo, error)
	discoverCLI func(string) arduino.CLIDiscoveryResult
	buildDoctor func(cfg config) (doctorRunner, func(), error)
	serveFn     func(workspaceFlags []string) error
}

func (d cliDeps) withDefaults() cliDeps {
	if d.goos == "" {
		d.goos = runtime.GOOS
	}
	if d.getenv == nil {
		d.getenv = os.Getenv
	}
	if d.getwd == nil {
		d.getwd = os.Getwd
	}
	if d.homeDir == nil {
		d.homeDir = os.UserHomeDir
	}
	if d.executable == nil {
		d.executable = os.Executable
	}
	if d.statFn == nil {
		d.statFn = os.Stat
	}
	if d.discoverCLI == nil {
		d.discoverCLI = arduino.DiscoverCLI
	}
	if d.buildDoctor == nil {
		d.buildDoctor = defaultBuildDoctor
	}
	return d
}

func defaultBuildDoctor(cfg config) (doctorRunner, func(), error) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: cfg.SlogLevel}))
	svc, _, cleanup, err := initDoctorService(cfg, logger)
	if err != nil {
		return nil, nil, err
	}
	return svc, cleanup, nil
}

func dispatch(args []string, stdout, stderr io.Writer, deps cliDeps) int {
	deps = deps.withDefaults()

	if len(args) == 0 {
		return runServeExit(nil, stderr, deps)
	}

	switch args[0] {
	case "serve":
		wsFlags, err := parseServeArgs(args[1:], stderr)
		if err != nil {
			if errors.Is(err, flag.ErrHelp) {
				printUsage(stdout)
				return 0
			}
			fmt.Fprintln(stderr, "Run 'arduino-mcp --help' for usage.")
			return 2
		}
		return runServeExit(wsFlags, stderr, deps)
	case "--version", "-v", "version":
		if len(args) > 1 {
			fmt.Fprintf(stderr, "arduino-mcp version: unexpected arguments: %s\nRun 'arduino-mcp --help' for usage.\n", strings.Join(args[1:], " "))
			return 2
		}
		fmt.Fprintf(stdout, "arduino-mcp %s\n", deps.version)
		return 0
	case "--help", "-h", "help":
		printUsage(stdout)
		return 0
	case "doctor":
		return runDoctor(args[1:], stdout, stderr, deps)
	case "init":
		return runInit(args[1:], stdout, stderr, deps)
	default:
		if isWorkspaceFlagArg(args[0]) {
			wsFlags, err := parseServeArgs(args, stderr)
			if err != nil {
				if errors.Is(err, flag.ErrHelp) {
					printUsage(stdout)
					return 0
				}
				fmt.Fprintln(stderr, "Run 'arduino-mcp --help' for usage.")
				return 2
			}
			return runServeExit(wsFlags, stderr, deps)
		}
		if strings.HasPrefix(args[0], "-") {
			fmt.Fprintf(stderr, "arduino-mcp: unknown flag %q\nRun 'arduino-mcp --help' for usage.\n", args[0])
		} else {
			fmt.Fprintf(stderr, "arduino-mcp: unknown command %q\nRun 'arduino-mcp --help' for usage.\n", args[0])
		}
		return 2
	}
}

func runServeExit(workspaceFlags []string, stderr io.Writer, deps cliDeps) int {
	if deps.serveFn == nil {
		fmt.Fprintln(stderr, "arduino-mcp fatal error: serve handler is not configured")
		return 1
	}
	if err := deps.serveFn(workspaceFlags); err != nil {
		fmt.Fprintf(stderr, "arduino-mcp fatal error: %v\n", err)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `arduino-mcp — MCP server and diagnostics for arduino-cli and embedded firmware

Usage:
  arduino-mcp [command] [flags]

Commands:
  serve       Run the MCP stdio server (default when no command is given)
  doctor      Inspect arduino-cli, workspace, cores, boards, and crash toolchains
  init        Generate or write MCP client configuration snippet
  version     Print version and exit
  help        Show this help message

Flags (global):
  -h, --help      Show help
  -v, --version   Print version

Subcommand flags:
  serve (and default stdio mode):
    --workspace   Pin workspace root directory (repeatable; overrides env and MCP roots)

  doctor:
    --json        Output structured JSON report
    --workspace   Pin workspace root directory (repeatable)

  init:
    --client      Target client: antigravity, claude, cursor, generic (default: generic)
    --workspace   Override workspace root directory
    --write       Atomically merge into the client's config file (not valid for generic)

Environment variables:
  ARDUINO_MCP_WORKSPACE          Sketch workspace root(s), OS path-list separated (default: MCP roots or cwd)
  ARDUINO_MCP_EXTRA_BUILD_ROOTS  Extra read-only build roots (OS path-list separated)
  ARDUINO_MCP_CLI_PATH           Explicit path to arduino-cli binary
  ARDUINO_MCP_LOG_LEVEL          Log level: debug, info, warn, error (default: info)
  ARDUINO_MCP_MEM_WARN_PCT       Flash/RAM warning threshold % (default: 80)
  ARDUINO_MCP_MEM_CRITICAL_PCT   Flash/RAM critical threshold % (default: 90)
  ARDUINO_MCP_APP_HTML           Optional local override HTML file for Workbench UI (regular UTF-8 .html/.htm <= 10 MiB)
`)
}

func runDoctor(args []string, stdout, stderr io.Writer, deps cliDeps) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	jsonOut := fs.Bool("json", false, "output structured JSON report")
	var wsFlags stringSliceFlag
	fs.Var(&wsFlags, "workspace", "workspace root directory (repeatable)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout)
			return 0
		}
		fmt.Fprintln(stderr, "Run 'arduino-mcp --help' for usage.")
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "arduino-mcp doctor: unexpected arguments: %s\nRun 'arduino-mcp --help' for usage.\n", strings.Join(fs.Args(), " "))
		return 2
	}

	cfg, err := loadConfigWithFlags(deps.getenv, deps.getwd, deps.discoverCLI, []string(wsFlags))
	if err != nil {
		return writeDoctorFatal(*jsonOut, nil, "", err, stdout, stderr)
	}

	runner, cleanup, err := deps.buildDoctor(cfg)
	if err != nil {
		return writeDoctorFatal(*jsonOut, cfg.Workspaces, string(cfg.WorkspaceSource), err, stdout, stderr)
	}
	if cleanup != nil {
		defer cleanup()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	envOut, envErr := runner.DoctorEnvironmentCheck(ctx, service.EnvironmentCheckInput{})
	if envErr != nil {
		return writeDoctorFatal(*jsonOut, cfg.Workspaces, string(cfg.WorkspaceSource), envErr, stdout, stderr)
	}
	if envOut == nil {
		envOut = &service.EnvironmentCheckOutput{
			OK:              false,
			CLIBinary:       cfg.CLIBinary,
			WorkspaceRoot:   cfg.Workspace,
			WorkspaceRoots:  cfg.Workspaces,
			WorkspaceSource: string(cfg.WorkspaceSource),
			Issues:          []string{"environment check returned no result"},
		}
	}

	rep := doctorReport{
		EnvironmentCheckOutput: envOut,
		Ports:                  []service.EnrichedPort{},
	}
	boardOut, boardErr := runner.BoardList(ctx, service.BoardListInput{})
	if boardErr != nil {
		rep.BoardListError = boardErr.Error()
	} else if boardOut != nil && len(boardOut.Ports) > 0 {
		rep.Ports = boardOut.Ports
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintf(stderr, "arduino-mcp doctor: failed to encode JSON: %v\n", err)
			return 1
		}
	} else {
		formatDoctorText(stdout, rep)
	}

	if rep.OK {
		return 0
	}
	return 1
}

func writeDoctorFatal(jsonMode bool, workspaces []string, source string, err error, stdout, stderr io.Writer) int {
	if jsonMode {
		primary := ""
		if len(workspaces) > 0 {
			primary = workspaces[0]
		}
		rep := doctorReport{
			EnvironmentCheckOutput: &service.EnvironmentCheckOutput{
				OK:              false,
				WorkspaceRoot:   primary,
				WorkspaceRoots:  workspaces,
				WorkspaceSource: source,
				Issues:          []string{err.Error()},
			},
			Ports: []service.EnrichedPort{},
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if encErr := enc.Encode(rep); encErr != nil {
			fmt.Fprintf(stderr, "arduino-mcp doctor: %v\n", err)
		}
		return 1
	}
	fmt.Fprintf(stderr, "arduino-mcp doctor: %v\n", err)
	return 1
}

func formatDoctorText(w io.Writer, rep doctorReport) {
	status := "OK"
	if !rep.OK {
		status = "ISSUES DETECTED"
	}
	fmt.Fprintf(w, "arduino-mcp doctor: %s\n\n", status)

	cliLine := rep.CLIBinary
	if rep.CLIDiscoverySource != "" {
		cliLine += fmt.Sprintf(" (source: %s)", rep.CLIDiscoverySource)
	}
	if rep.CLIVersion != "" {
		fmt.Fprintf(w, "[OK]   arduino-cli: %s — version %s\n", cliLine, rep.CLIVersion)
	} else {
		fmt.Fprintf(w, "[FAIL] arduino-cli: %s\n", cliLine)
	}

	if rep.DataDir != "" {
		fmt.Fprintf(w, "[OK]   data_dir: %s\n", rep.DataDir)
	} else {
		fmt.Fprintln(w, "[INFO] data_dir: (not reported)")
	}

	wsLine := rep.WorkspaceRoot
	if rep.WorkspaceSource != "" {
		wsLine += fmt.Sprintf(" (source: %s)", rep.WorkspaceSource)
	}
	fmt.Fprintf(w, "[OK]   workspace: %s\n", wsLine)
	if len(rep.WorkspaceRoots) > 1 {
		for _, root := range rep.WorkspaceRoots[1:] {
			fmt.Fprintf(w, "[OK]   workspace_root: %s\n", root)
		}
	}
	for _, root := range rep.ExtraBuildRoots {
		fmt.Fprintf(w, "[OK]   extra_build_root: %s\n", root)
	}

	fmt.Fprintln(w, "\nInstalled cores:")
	if len(rep.InstalledCores) == 0 {
		fmt.Fprintln(w, "  (none reported)")
	} else {
		for _, core := range rep.InstalledCores {
			line := fmt.Sprintf("  - %s %s", core.ID, core.InstalledVersion)
			if core.Name != "" {
				line += fmt.Sprintf(" (%s)", core.Name)
			}
			if core.LatestVersion != "" && core.LatestVersion != core.InstalledVersion {
				line += fmt.Sprintf(" [latest: %s]", core.LatestVersion)
			}
			fmt.Fprintln(w, line)
		}
	}

	fmt.Fprintln(w, "\nDetected boards / ports:")
	if rep.BoardListError != "" {
		fmt.Fprintf(w, "  [INFO] board list unavailable: %s\n", rep.BoardListError)
	} else if len(rep.Ports) == 0 {
		fmt.Fprintln(w, "  (none connected)")
	} else {
		for _, p := range rep.Ports {
			label := p.Address
			if p.ProtocolLabel != "" {
				label += " (" + p.ProtocolLabel + ")"
			}
			if len(p.MatchingBoards) > 0 {
				var boards []string
				for _, mb := range p.MatchingBoards {
					boards = append(boards, fmt.Sprintf("%s [%s]", mb.Name, mb.FQBN))
				}
				label += " — " + strings.Join(boards, ", ")
			}
			fmt.Fprintf(w, "  - %s\n", label)
		}
	}

	fmt.Fprintln(w, "\nCrash-decode toolchains:")
	for _, probe := range rep.ToolchainProbes {
		switch probe.Status {
		case "found":
			detail := probe.Addr2LinePath
			if probe.Version != "" {
				detail += " (v" + probe.Version + ")"
			}
			fmt.Fprintf(w, "  [OK]   %s: %s\n", probe.Arch, detail)
		case "not_installed":
			msg := "not installed"
			if probe.Hint != "" {
				msg += " — " + probe.Hint
			}
			fmt.Fprintf(w, "  [INFO] %s: %s\n", probe.Arch, msg)
		default:
			msg := probe.Error
			if msg == "" {
				msg = "probe error"
			}
			if probe.Hint != "" {
				msg += " — " + probe.Hint
			}
			fmt.Fprintf(w, "  [FAIL] %s: %s\n", probe.Arch, msg)
		}
	}

	if len(rep.Issues) > 0 {
		fmt.Fprintln(w, "\nIssues:")
		for _, issue := range rep.Issues {
			fmt.Fprintf(w, "  [FAIL] %s\n", issue)
		}
	}
}

func runInit(args []string, stdout, stderr io.Writer, deps cliDeps) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	client := fs.String("client", "generic", "target MCP client: antigravity, claude, cursor, generic")
	workspaceFlag := fs.String("workspace", "", "override workspace directory")
	write := fs.Bool("write", false, "atomically merge into the target client config file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout)
			return 0
		}
		fmt.Fprintln(stderr, "Run 'arduino-mcp --help' for usage.")
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "arduino-mcp init: unexpected arguments: %s\nRun 'arduino-mcp --help' for usage.\n", strings.Join(fs.Args(), " "))
		return 2
	}

	normClient := strings.ToLower(strings.TrimSpace(*client))
	switch normClient {
	case "antigravity", "claude", "cursor", "generic":
	default:
		fmt.Fprintf(stderr, "arduino-mcp init: unsupported --client %q (expected: antigravity, claude, cursor, generic)\nRun 'arduino-mcp --help' for usage.\n", *client)
		return 2
	}
	if *write && normClient == "generic" {
		fmt.Fprintln(stderr, "arduino-mcp init: --write requires --client antigravity, claude, or cursor\nRun 'arduino-mcp --help' for usage.")
		return 2
	}

	exePath := "arduino-mcp"
	if resolved, err := deps.executable(); err == nil && strings.TrimSpace(resolved) != "" {
		exePath = resolved
	}

	cliRes := deps.discoverCLI(deps.getenv("ARDUINO_MCP_CLI_PATH"))
	ws := resolveInitWorkspace(*workspaceFlag, deps)

	envMap := map[string]string{}
	if ws != "" {
		envMap["ARDUINO_MCP_WORKSPACE"] = ws
	}
	if cliRes.Source != arduino.CLISourceDefault && strings.TrimSpace(cliRes.Path) != "" {
		envMap["ARDUINO_MCP_CLI_PATH"] = cliRes.Path
	}

	entry := mcpServerEntry{
		Command: exePath,
		Args:    []string{"serve"},
	}
	if len(envMap) > 0 {
		entry.Env = envMap
	}

	home := ""
	if normClient != "generic" {
		if h, err := deps.homeDir(); err == nil {
			home = h
		}
	}

	if *write {
		targetPath, err := resolveClientConfigPath(normClient, deps.goos, deps.getenv, home)
		if err != nil {
			fmt.Fprintf(stderr, "arduino-mcp init: %v\n", err)
			return 1
		}
		if err := writeMergedMCPConfig(targetPath, entry); err != nil {
			fmt.Fprintf(stderr, "arduino-mcp init: %v\n", err)
			return 1
		}
		entryJSON, _ := json.MarshalIndent(entry, "", "  ")
		fmt.Fprintf(stdout, "Updated %s\nmcpServers[\"arduino-mcp\"] = %s\n", targetPath, string(entryJSON))
		return 0
	}

	snippet := struct {
		MCPServers map[string]mcpServerEntry `json:"mcpServers"`
	}{
		MCPServers: map[string]mcpServerEntry{
			"arduino-mcp": entry,
		},
	}
	snippetBytes, err := json.MarshalIndent(snippet, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "arduino-mcp init: failed to encode snippet: %v\n", err)
		return 1
	}

	if normClient != "generic" {
		if targetPath, err := resolveClientConfigPath(normClient, deps.goos, deps.getenv, home); err == nil {
			fmt.Fprintf(stdout, "Target config (%s): %s\n\n", normClient, targetPath)
		}
	}
	fmt.Fprintf(stdout, "%s\n", string(snippetBytes))
	return 0
}

func resolveInitWorkspace(flagWS string, deps cliDeps) string {
	if trimmed := strings.TrimSpace(flagWS); trimmed != "" {
		return trimmed
	}
	if envWS := strings.TrimSpace(deps.getenv("ARDUINO_MCP_WORKSPACE")); envWS != "" {
		return envWS
	}
	if home, err := deps.homeDir(); err == nil && strings.TrimSpace(home) != "" {
		var candidate string
		if deps.goos == "linux" {
			candidate = joinClientPath(deps.goos, home, "Arduino")
		} else {
			candidate = joinClientPath(deps.goos, home, "Documents", "Arduino")
		}
		if fi, statErr := deps.statFn(candidate); statErr == nil && fi.IsDir() {
			return candidate
		}
	}
	if wd, err := deps.getwd(); err == nil {
		return wd
	}
	return ""
}

func resolveClientConfigPath(client, goos string, getenv func(string) string, homeDir string) (string, error) {
	switch client {
	case "antigravity":
		if strings.TrimSpace(homeDir) == "" {
			return "", errors.New("could not determine user home directory for antigravity config")
		}
		return joinClientPath(goos, homeDir, ".gemini", "config", "mcp_config.json"), nil
	case "cursor":
		if strings.TrimSpace(homeDir) == "" {
			return "", errors.New("could not determine user home directory for cursor config")
		}
		return joinClientPath(goos, homeDir, ".cursor", "mcp.json"), nil
	case "claude":
		switch goos {
		case "windows":
			if getenv == nil {
				return "", errors.New("APPDATA environment variable is required for claude config on Windows")
			}
			appData := strings.TrimSpace(getenv("APPDATA"))
			if appData == "" {
				return "", errors.New("APPDATA environment variable is empty; cannot locate claude_desktop_config.json")
			}
			return joinClientPath(goos, appData, "Claude", "claude_desktop_config.json"), nil
		case "darwin":
			if strings.TrimSpace(homeDir) == "" {
				return "", errors.New("could not determine user home directory for claude config")
			}
			return joinClientPath(goos, homeDir, "Library", "Application Support", "Claude", "claude_desktop_config.json"), nil
		default:
			if strings.TrimSpace(homeDir) == "" {
				return "", errors.New("could not determine user home directory for claude config")
			}
			return joinClientPath(goos, homeDir, ".config", "Claude", "claude_desktop_config.json"), nil
		}
	default:
		return "", fmt.Errorf("no default config file path for client %q", client)
	}
}

func joinClientPath(goos, base string, elems ...string) string {
	sep := "/"
	if goos == "windows" {
		sep = `\`
	}
	parts := make([]string, 0, len(elems)+1)
	parts = append(parts, strings.TrimRight(base, `\/`))
	for _, elem := range elems {
		parts = append(parts, strings.Trim(elem, `\/`))
	}
	return strings.Join(parts, sep)
}

func writeMergedMCPConfig(targetPath string, entry mcpServerEntry) error {
	var existing []byte
	fileMode := os.FileMode(0o600)
	if fi, err := os.Stat(targetPath); err == nil {
		if fi.IsDir() {
			return fmt.Errorf("config target %q is a directory", targetPath)
		}
		fileMode = fi.Mode().Perm()
		data, readErr := os.ReadFile(targetPath)
		if readErr != nil {
			return fmt.Errorf("failed to read existing config %q: %w", targetPath, readErr)
		}
		existing = data
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to inspect config %q: %w", targetPath, err)
	}

	merged, err := mergeMCPConfigJSON(existing, entry)
	if err != nil {
		return fmt.Errorf("refusing to overwrite %q: %w", targetPath, err)
	}

	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}
	return writeFileAtomic(targetPath, merged, fileMode)
}

func mergeMCPConfigJSON(existing []byte, entry mcpServerEntry) ([]byte, error) {
	top := make(map[string]json.RawMessage)
	if len(existing) > 0 {
		trimmed := bytes.TrimSpace(existing)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil, errors.New("existing config is not a valid JSON object")
		}
		if err := json.Unmarshal(trimmed, &top); err != nil {
			return nil, fmt.Errorf("existing config is invalid JSON: %w", err)
		}
	}

	servers := make(map[string]json.RawMessage)
	if rawServers, ok := top["mcpServers"]; ok {
		trimmedServers := bytes.TrimSpace(rawServers)
		if len(trimmedServers) == 0 || trimmedServers[0] != '{' {
			return nil, errors.New("existing 'mcpServers' field is not a JSON object")
		}
		if err := json.Unmarshal(trimmedServers, &servers); err != nil {
			return nil, fmt.Errorf("existing 'mcpServers' field is invalid JSON: %w", err)
		}
	}

	entryBytes, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	servers["arduino-mcp"] = json.RawMessage(entryBytes)

	serversBytes, err := json.Marshal(servers)
	if err != nil {
		return nil, err
	}
	top["mcpServers"] = json.RawMessage(serversBytes)

	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func writeFileAtomic(targetPath string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".arduino-mcp-*.tmp")
	if err != nil {
		return fmt.Errorf("failed to create temporary config file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() {
		_ = os.Remove(tmpPath)
	}

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		return fmt.Errorf("failed to write temporary config file: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(mode); err != nil {
			_ = tmp.Close()
			cleanupTmp()
			return fmt.Errorf("failed to set config file permissions: %w", err)
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		return fmt.Errorf("failed to sync temporary config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanupTmp()
		return fmt.Errorf("failed to close temporary config file: %w", err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		cleanupTmp()
		return fmt.Errorf("failed to atomically replace config file: %w", err)
	}
	return nil
}
