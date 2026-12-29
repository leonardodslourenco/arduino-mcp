package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/crash"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
	"github.com/leonardodslourenco/arduino-mcp/internal/mcpserver"
	"github.com/leonardodslourenco/arduino-mcp/internal/memreport"
	"github.com/leonardodslourenco/arduino-mcp/internal/serialmon"
	"github.com/leonardodslourenco/arduino-mcp/internal/service"
	"github.com/leonardodslourenco/arduino-mcp/internal/webui"
)

// appVersion can be overridden at build time via -ldflags "-X main.appVersion=...".
// When left as "dev", resolveVersion falls back to runtime/debug.ReadBuildInfo
// (so `go install ...@vX.Y.Z` reports X.Y.Z automatically).
var appVersion = "dev"

var pseudoVersionRe = regexp.MustCompile(`(?:^|-|\.)\d{14}-[0-9a-f]{12}(?:\+dirty)?$`)

func resolveVersion(configured string, readBuildInfo func() (*debug.BuildInfo, bool)) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(configured), "v")
	if trimmed != "" && trimmed != "dev" {
		return trimmed
	}
	if readBuildInfo == nil {
		return "dev"
	}
	info, ok := readBuildInfo()
	if !ok || info == nil {
		return "dev"
	}

	var rev string
	var modified bool
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			rev = strings.TrimSpace(setting.Value)
		case "vcs.modified":
			modified = strings.TrimSpace(setting.Value) == "true"
		}
	}

	ver := strings.TrimPrefix(strings.TrimSpace(info.Main.Version), "v")
	isDirty := modified || strings.HasSuffix(ver, "+dirty")
	if ver != "" && ver != "(devel)" && !isDirty && !pseudoVersionRe.MatchString(ver) {
		return ver
	}
	if rev != "" {
		if len(rev) > 7 {
			rev = rev[:7]
		}
		if isDirty {
			return "dev+" + rev + "-dirty"
		}
		return "dev+" + rev
	}
	return "dev"
}

type config struct {
	Workspace          string
	Workspaces         []string
	WorkspaceSource    fsguard.WorkspaceSource
	WorkspacePinned    bool
	ExtraBuildRoots    []*fsguard.ReadOnlyRootGuard
	CLIBinary          string
	CLIDiscoverySource arduino.CLIDiscoverySource
	SlogLevel          slog.Level
	MemConfig          memreport.Config
	UIProvider         webui.Provider
}

func main() {
	version := resolveVersion(appVersion, debug.ReadBuildInfo)
	exitCode := dispatch(os.Args[1:], os.Stdout, os.Stderr, cliDeps{
		version: version,
		serveFn: func(workspaceFlags []string) error {
			// ADR-001: Capture the real MCP stdout handle immediately and isolate os.Stdout + stdlib log to stderr.
			mcpOut := os.Stdout
			os.Stdout = os.Stderr
			log.SetOutput(os.Stderr)
			if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
				fmt.Fprintln(os.Stderr, "arduino-mcp: running in MCP stdio mode; waiting for JSON-RPC on stdin (use --help or 'doctor' for CLI commands).")
			}
			return run(mcpOut, version, workspaceFlags)
		},
	})
	if exitCode != 0 {
		os.Exit(exitCode)
	}
}

func initDoctorService(cfg config, logger *slog.Logger) (*service.DoctorService, *fsguard.WorkspaceSet, func(), error) {
	wsRoots := cfg.Workspaces
	if len(wsRoots) == 0 && cfg.Workspace != "" {
		wsRoots = []string{cfg.Workspace}
	}
	wsSet, err := fsguard.NewWorkspaceSet(wsRoots, cfg.WorkspaceSource, cfg.WorkspacePinned)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("init workspace set: %w", err)
	}

	clock := domain.RealClock{}
	runner := execx.NewOSRunner(clock)
	cli := arduino.NewCLIAdapter(runner, wsSet, cfg.CLIBinary, clock)
	artResolver := artifacts.NewResolver(wsSet, cfg.ExtraBuildRoots, clock)
	tcResolver := crash.NewPackageToolchainResolver(crash.NewCachedDataDirProvider(
		crash.DataDirProviderFunc(func(ctx context.Context) (string, error) {
			dump, dumpErr := cli.ConfigDump(ctx)
			if dumpErr != nil {
				return "", dumpErr
			}
			if dump == nil {
				return "", nil
			}
			return dump.DataDir, nil
		}),
		60*time.Second,
		clock,
	))
	crashDecoder := crash.NewAddr2LineDecoder(artResolver, tcResolver, runner)
	serialCoord := serialmon.NewPortCoordinator(
		serialmon.NewRealSerialOpener(),
		serialmon.WithClock(clock),
		serialmon.WithLogger(logger),
	)
	memReporter, err := memreport.NewReporter(wsSet, cfg.ExtraBuildRoots, clock, cfg.MemConfig)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("init memory reporter: %w", err)
	}

	svc, err := service.NewDoctorService(service.Deps{
		CLI:                cli,
		Artifacts:          artResolver,
		Crash:              crashDecoder,
		Serial:             serialCoord,
		Memory:             memReporter,
		Workspace:          wsSet,
		ExtraRoots:         cfg.ExtraBuildRoots,
		Clock:              clock,
		Logger:             logger,
		CLIBinary:          cfg.CLIBinary,
		CLIDiscoverySource: string(cfg.CLIDiscoverySource),
		MemConfig:          cfg.MemConfig,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("init doctor service: %w", err)
	}

	cleanup := func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		if closeErr := svc.CloseAll(cleanupCtx); closeErr != nil {
			logger.Error("service shutdown cleanup returned error", "error", closeErr)
		}
	}
	return svc, wsSet, cleanup, nil
}

func run(mcpOut *os.File, version string, workspaceFlags []string) error {
	cfg, err := loadConfigWithFlags(os.Getenv, os.Getwd, arduino.DiscoverCLI, workspaceFlags)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level: cfg.SlogLevel,
	}))
	slog.SetDefault(logger)

	svc, wsSet, cleanup, err := initDoctorService(cfg, logger)
	if err != nil {
		return err
	}
	defer cleanup()

	srv, err := mcpserver.New(svc, mcpserver.Options{
		Version:        version,
		Logger:         logger,
		WorkspaceRoots: wsSet,
		UIProvider:     cfg.UIProvider,
		OnShutdown:     svc.CloseAll,
	})
	if err != nil {
		return fmt.Errorf("init mcp server: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("starting arduino-mcp stdio server",
		"version", version,
		"workspace", wsSet.Root(),
		"workspaces", wsSet.Roots(),
		"workspace_source", string(wsSet.Source()),
		"workspace_pinned", wsSet.IsPinned(),
		"cli_binary", cfg.CLIBinary,
		"cli_discovery_source", string(cfg.CLIDiscoverySource),
		"extra_build_roots", len(cfg.ExtraBuildRoots),
	)

	transport := &mcp.IOTransport{
		Reader: os.Stdin,
		Writer: mcpOut,
	}
	return srv.Run(ctx, transport)
}

func loadConfig(getenv func(string) string, getwd func() (string, error)) (config, error) {
	return loadConfigWithFlags(getenv, getwd, arduino.DiscoverCLI, nil)
}

func loadConfigWithDiscover(
	getenv func(string) string,
	getwd func() (string, error),
	discover func(string) arduino.CLIDiscoveryResult,
) (config, error) {
	return loadConfigWithFlags(getenv, getwd, discover, nil)
}

func loadConfigWithFlags(
	getenv func(string) string,
	getwd func() (string, error),
	discover func(string) arduino.CLIDiscoveryResult,
	workspaceFlags []string,
) (config, error) {
	var (
		workspaces []string
		wsSource   fsguard.WorkspaceSource
		wsPinned   bool
	)
	if len(workspaceFlags) > 0 {
		workspaces = make([]string, 0, len(workspaceFlags))
		for _, raw := range workspaceFlags {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				return config{}, domain.NewError(
					domain.ErrValidation,
					"workspace flag value must not be empty",
					"Provide a valid directory path for --workspace.",
				)
			}
			workspaces = append(workspaces, trimmed)
		}
		wsSource = fsguard.WorkspaceSourceFlag
		wsPinned = true
	} else if rawEnv := getenv("ARDUINO_MCP_WORKSPACE"); strings.TrimSpace(rawEnv) != "" {
		for _, entry := range filepath.SplitList(rawEnv) {
			if trimmed := strings.TrimSpace(entry); trimmed != "" {
				workspaces = append(workspaces, trimmed)
			}
		}
		if len(workspaces) > 0 {
			wsSource = fsguard.WorkspaceSourceEnv
			wsPinned = true
		}
	}
	if len(workspaces) == 0 {
		wd, err := getwd()
		if err != nil {
			return config{}, domain.WrapError(
				domain.ErrValidation,
				"failed to determine current working directory for workspace root",
				"Set ARDUINO_MCP_WORKSPACE or pass --workspace explicitly.",
				err,
			)
		}
		workspaces = []string{wd}
		wsSource = fsguard.WorkspaceSourceCWD
		wsPinned = false
	}

	extraRoots, err := fsguard.ParseExtraBuildRoots(getenv("ARDUINO_MCP_EXTRA_BUILD_ROOTS"))
	if err != nil {
		return config{}, err
	}

	if discover == nil {
		discover = arduino.DiscoverCLI
	}
	cliRes := discover(getenv("ARDUINO_MCP_CLI_PATH"))

	logLevelRaw := strings.ToLower(strings.TrimSpace(getenv("ARDUINO_MCP_LOG_LEVEL")))
	if logLevelRaw == "" {
		logLevelRaw = "info"
	}
	slogLevel, err := parseLogLevel(logLevelRaw)
	if err != nil {
		return config{}, err
	}

	warnPct, err := parseOptionalPct(getenv("ARDUINO_MCP_MEM_WARN_PCT"), memreport.DefaultWarnPct, "ARDUINO_MCP_MEM_WARN_PCT")
	if err != nil {
		return config{}, err
	}
	critPct, err := parseOptionalPct(getenv("ARDUINO_MCP_MEM_CRITICAL_PCT"), memreport.DefaultCriticalPct, "ARDUINO_MCP_MEM_CRITICAL_PCT")
	if err != nil {
		return config{}, err
	}
	memCfg, err := memreport.NormalizeConfig(memreport.Config{
		WarnPct:     warnPct,
		CriticalPct: critPct,
	})
	if err != nil {
		return config{}, err
	}

	uiProvider, err := webui.NewProvider(getenv("ARDUINO_MCP_APP_HTML"))
	if err != nil {
		return config{}, err
	}

	return config{
		Workspace:          workspaces[0],
		Workspaces:         workspaces,
		WorkspaceSource:    wsSource,
		WorkspacePinned:    wsPinned,
		ExtraBuildRoots:    extraRoots,
		CLIBinary:          cliRes.Path,
		CLIDiscoverySource: cliRes.Source,
		SlogLevel:          slogLevel,
		MemConfig:          memCfg,
		UIProvider:         uiProvider,
	}, nil
}

func parseLogLevel(level string) (slog.Level, error) {
	switch level {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid ARDUINO_MCP_LOG_LEVEL %q", level),
			"Supported log levels are: debug, info, warn, error.",
		)
	}
}

func parseOptionalPct(raw string, def float64, envName string) (float64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return def, nil
	}
	val, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return 0, domain.WrapError(
			domain.ErrValidation,
			fmt.Sprintf("invalid %s value %q: must be a number", envName, raw),
			"Set a finite percentage value in (0, 100].",
			err,
		)
	}
	if math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 || val > 100 {
		return 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid %s value %v: must be in (0, 100]", envName, val),
			"Set a finite percentage value in (0, 100].",
		)
	}
	return val, nil
}
