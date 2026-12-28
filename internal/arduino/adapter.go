package arduino

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

const (
	defaultBinaryPath          = "arduino-cli"
	defaultMetadataTimeout     = 15 * time.Second
	defaultCompileTimeout      = 180 * time.Second
	defaultUploadTimeout       = 120 * time.Second
	defaultLibSearchTimeout    = 30 * time.Second
	defaultCoreInstallTimeout  = 300 * time.Second
	defaultLibInstallTimeout   = 180 * time.Second
	defaultMetadataCap         = 2 * 1024 * 1024
	defaultBuildOutputCap      = 4 * 1024 * 1024
	defaultBoardListAllCap     = 128 * 1024 * 1024
	defaultBoardListAllTimeout = 30 * time.Second
	maxBoardListAllEntries     = 20000
	defaultLibSearchCap        = 16 * 1024 * 1024
	defaultLibSearchLimit      = 25
	maxLibSearchLimit          = 100
	maxBoardQueryLength        = 128
	maxErrorDetailBytes        = 64 * 1024
)

const unsafeInstallEnvKey = "ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL"

var allowedWarningsLevels = map[string]struct{}{
	"":        {},
	"none":    {},
	"default": {},
	"more":    {},
	"all":     {},
}

var portAccessDeniedPatterns = []string{
	"access is denied",
	"winerror 5",
	"permissionerror",
	"permission denied",
	"resource busy",
	"device or resource busy",
}

const maxMissingHeaderBytes = 128

var (
	coreIDRegex            = regexp.MustCompile(`^[a-zA-Z0-9._-]+:[a-zA-Z0-9._-]+$`)
	coreNotFoundWithIDRe   = regexp.MustCompile(`(?i)platform\s+['"]?([a-zA-Z0-9._-]+:[a-zA-Z0-9._-]+)['"]?\s+(?:not\s+found|is\s+not\s+installed|not\s+installed)`)
	coreNotInstalledBareRe = regexp.MustCompile(`(?i)platform\s+not\s+installed`)
	gccMissingHeaderRe     = regexp.MustCompile(`(?i)fatal error:\s+([^\s:'"<>]+):\s+No such file or directory`)
	clangMissingHeaderRe   = regexp.MustCompile(`(?i)error:\s+['"]([^\s:'"<>]+)['"]\s+file not found`)
)

// Client defines the narrow interface for interacting with arduino-cli v1.
type Client interface {
	Version(ctx context.Context) (*VersionInfo, error)
	ConfigDump(ctx context.Context) (*ConfigDumpResult, error)
	CoreList(ctx context.Context) ([]InstalledCore, error)
	CoreInstall(ctx context.Context, req CoreInstallRequest) (*CoreInstallResult, error)
	BoardList(ctx context.Context) ([]DetectedPort, error)
	BoardListAll(ctx context.Context, req BoardListAllRequest) ([]BoardSummary, error)
	BoardDetails(ctx context.Context, fqbn string) (*BoardDetails, error)
	LibList(ctx context.Context, req LibListRequest) ([]InstalledLibrary, error)
	LibSearch(ctx context.Context, req LibSearchRequest) (*LibSearchResult, error)
	LibInstall(ctx context.Context, req LibInstallRequest) (*LibInstallResult, error)
	Compile(ctx context.Context, req CompileRequest) (*CompileResult, error)
	Upload(ctx context.Context, req UploadRequest) (*UploadResult, error)
}

// CLIAdapter implements Client by invoking arduino-cli v1 with --json through execx.CommandRunner.
type CLIAdapter struct {
	runner     execx.CommandRunner
	guard      fsguard.PathGuard
	binaryPath string
}

// NewCLIAdapter creates a CLIAdapter backed by runner and workspace PathGuard.
func NewCLIAdapter(runner execx.CommandRunner, guard fsguard.PathGuard, binaryPath string, _ domain.Clock) *CLIAdapter {
	if strings.TrimSpace(binaryPath) == "" {
		binaryPath = defaultBinaryPath
	}
	return &CLIAdapter{
		runner:     runner,
		guard:      guard,
		binaryPath: binaryPath,
	}
}

// Version queries `arduino-cli version --json`.
func (a *CLIAdapter) Version(ctx context.Context) (*VersionInfo, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           []string{"version", "--json"},
		Timeout:        defaultMetadataTimeout,
		MaxStdoutBytes: defaultMetadataCap,
		MaxStderrBytes: defaultMetadataCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli version"); err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, domain.NewError(
			domain.ErrInternal,
			fmt.Sprintf("arduino-cli version exited with status %d", res.ExitCode),
			"Verify your arduino-cli installation.",
		).WithDetails(commandFailureDetails(res))
	}

	var raw struct {
		Application   string `json:"Application"`
		VersionString string `json:"VersionString"`
		Commit        string `json:"Commit"`
		Status        string `json:"Status"`
		Date          string `json:"Date"`
	}
	if err := json.Unmarshal(res.Stdout, &raw); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli version JSON output",
			"Ensure arduino-cli >= 1.0 is installed and supports --json output.",
			err,
		)
	}
	if strings.TrimSpace(raw.VersionString) == "" {
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"arduino-cli version JSON output did not contain VersionString",
			"Ensure arduino-cli >= 1.0 is installed.",
		)
	}
	return &VersionInfo{
		Application:   raw.Application,
		VersionString: raw.VersionString,
		Commit:        raw.Commit,
		Status:        raw.Status,
		Date:          raw.Date,
	}, nil
}

// ConfigDump queries `arduino-cli config dump --json` and parses v1 `config.directories`,
// falling back to `arduino-cli config get directories --json` when default installs omit `data`.
func (a *CLIAdapter) ConfigDump(ctx context.Context) (*ConfigDumpResult, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           []string{"config", "dump", "--json"},
		Timeout:        defaultMetadataTimeout,
		MaxStdoutBytes: defaultMetadataCap,
		MaxStderrBytes: defaultMetadataCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli config dump"); err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, domain.NewError(
			domain.ErrInternal,
			fmt.Sprintf("arduino-cli config dump exited with status %d", res.ExitCode),
			"Verify your arduino-cli configuration.",
		).WithDetails(commandFailureDetails(res))
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(res.Stdout, &top); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli config dump JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			err,
		)
	}

	configRaw, hasConfig := top["config"]
	if !hasConfig {
		if _, hasLegacyDirs := top["directories"]; hasLegacyDirs {
			return nil, domain.NewError(
				domain.ErrParseJSON,
				"incompatible arduino-cli v0.x config dump JSON shape (top-level 'directories' without 'config')",
				"Upgrade to arduino-cli >= 1.0.",
			)
		}
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"arduino-cli config dump JSON missing 'config' object",
			"Upgrade to arduino-cli >= 1.0 and verify your arduino-cli configuration.",
		)
	}

	type configDirectories struct {
		Data      string `json:"data"`
		Downloads string `json:"downloads"`
		User      string `json:"user"`
	}
	var cfg struct {
		Directories configDirectories `json:"directories"`
	}
	if err := json.Unmarshal(configRaw, &cfg); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse config.directories from arduino-cli config dump",
			"Upgrade to arduino-cli >= 1.0.",
			err,
		)
	}
	result := &ConfigDumpResult{
		DataDir:      cfg.Directories.Data,
		DownloadsDir: cfg.Directories.Downloads,
		UserDir:      cfg.Directories.User,
	}
	if strings.TrimSpace(result.DataDir) != "" {
		return result, nil
	}

	getRes, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           []string{"config", "get", "directories", "--json"},
		Timeout:        defaultMetadataTimeout,
		MaxStdoutBytes: defaultMetadataCap,
		MaxStderrBytes: defaultMetadataCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(getRes, "arduino-cli config get directories"); err != nil {
		return nil, err
	}
	if getRes.ExitCode != 0 {
		return result, nil
	}

	var dirs configDirectories
	if err := json.Unmarshal(getRes.Stdout, &dirs); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli config get directories JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			err,
		)
	}
	if strings.TrimSpace(result.DataDir) == "" {
		result.DataDir = dirs.Data
	}
	if strings.TrimSpace(result.DownloadsDir) == "" {
		result.DownloadsDir = dirs.Downloads
	}
	if strings.TrimSpace(result.UserDir) == "" {
		result.UserDir = dirs.User
	}
	return result, nil
}

// BoardList queries `arduino-cli board list --json` and parses v1 `detected_ports`.
func (a *CLIAdapter) BoardList(ctx context.Context) ([]DetectedPort, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           []string{"board", "list", "--json"},
		Timeout:        defaultMetadataTimeout,
		MaxStdoutBytes: defaultMetadataCap,
		MaxStderrBytes: defaultMetadataCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli board list"); err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, domain.NewError(
			domain.ErrInternal,
			fmt.Sprintf("arduino-cli board list exited with status %d", res.ExitCode),
			"Verify arduino-cli can enumerate connected serial ports.",
		).WithDetails(commandFailureDetails(res))
	}

	trimmed := bytes.TrimSpace(res.Stdout)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"incompatible arduino-cli v0.x board list JSON shape (top-level array)",
			"Upgrade to arduino-cli >= 1.0.",
		)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli board list JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			err,
		)
	}
	portsRaw, hasPorts := top["detected_ports"]
	if !hasPorts {
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"arduino-cli board list JSON missing 'detected_ports'",
			"Upgrade to arduino-cli >= 1.0.",
		)
	}

	var rawPorts []struct {
		MatchingBoards []struct {
			Name string `json:"name"`
			FQBN string `json:"fqbn"`
		} `json:"matching_boards"`
		Port struct {
			Address       string            `json:"address"`
			Label         string            `json:"label"`
			Protocol      string            `json:"protocol"`
			ProtocolLabel string            `json:"protocol_label"`
			HardwareID    string            `json:"hardware_id"`
			Properties    map[string]string `json:"properties"`
		} `json:"port"`
	}
	if err := json.Unmarshal(portsRaw, &rawPorts); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to decode detected_ports from arduino-cli board list",
			"Upgrade to arduino-cli >= 1.0.",
			err,
		)
	}

	ports := make([]DetectedPort, 0, len(rawPorts))
	for _, item := range rawPorts {
		dp := DetectedPort{
			Address:       item.Port.Address,
			Label:         item.Port.Label,
			Protocol:      item.Port.Protocol,
			ProtocolLabel: item.Port.ProtocolLabel,
			HardwareID:    item.Port.HardwareID,
			Properties:    item.Port.Properties,
		}
		if len(item.MatchingBoards) > 0 {
			dp.MatchingBoards = make([]MatchingBoard, 0, len(item.MatchingBoards))
			for _, mb := range item.MatchingBoards {
				dp.MatchingBoards = append(dp.MatchingBoards, MatchingBoard{
					Name: mb.Name,
					FQBN: mb.FQBN,
				})
			}
		}
		ports = append(ports, dp)
	}
	return ports, nil
}

// CoreList queries `arduino-cli core list --json` and parses v1 `platforms`.
func (a *CLIAdapter) CoreList(ctx context.Context) ([]InstalledCore, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           []string{"core", "list", "--json"},
		Timeout:        defaultMetadataTimeout,
		MaxStdoutBytes: defaultBuildOutputCap,
		MaxStderrBytes: defaultMetadataCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli core list"); err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, domain.NewError(
			domain.ErrInternal,
			fmt.Sprintf("arduino-cli core list exited with status %d", res.ExitCode),
			"Verify your arduino-cli installation and board package index.",
		).WithDetails(commandFailureDetails(res))
	}

	trimmed := bytes.TrimSpace(res.Stdout)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"incompatible arduino-cli v0.x core list JSON shape (top-level array)",
			"Upgrade to arduino-cli >= 1.0.",
		)
	}

	type rawRelease struct {
		Name string `json:"name"`
	}
	var payload struct {
		Platforms []struct {
			ID               string                `json:"id"`
			Name             string                `json:"name"`
			Maintainer       string                `json:"maintainer"`
			InstalledVersion string                `json:"installed_version"`
			LatestVersion    string                `json:"latest_version"`
			Releases         map[string]rawRelease `json:"releases"`
		} `json:"platforms"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli core list JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			err,
		)
	}

	cores := make([]InstalledCore, 0, len(payload.Platforms))
	for _, p := range payload.Platforms {
		name := ""
		if rel, ok := p.Releases[p.InstalledVersion]; ok && strings.TrimSpace(rel.Name) != "" {
			name = rel.Name
		} else if rel, ok := p.Releases[p.LatestVersion]; ok && strings.TrimSpace(rel.Name) != "" {
			name = rel.Name
		} else if len(p.Releases) > 0 {
			versions := make([]string, 0, len(p.Releases))
			for v := range p.Releases {
				versions = append(versions, v)
			}
			sort.Strings(versions)
			for _, v := range versions {
				if relName := strings.TrimSpace(p.Releases[v].Name); relName != "" {
					name = p.Releases[v].Name
					break
				}
			}
		}
		if name == "" {
			name = p.Name
		}
		cores = append(cores, InstalledCore{
			ID:               p.ID,
			Name:             name,
			InstalledVersion: p.InstalledVersion,
			LatestVersion:    p.LatestVersion,
			Maintainer:       p.Maintainer,
		})
	}
	sort.Slice(cores, func(i, j int) bool {
		return cores[i].ID < cores[j].ID
	})
	return cores, nil
}

// Compile validates all arguments against fsguard, ensures the build directory exists
// within the workspace, runs `arduino-cli compile --json`, and parses build outputs.
func (a *CLIAdapter) Compile(ctx context.Context, req CompileRequest) (*CompileResult, error) {
	if err := a.ensureReady(true); err != nil {
		return nil, err
	}
	if err := fsguard.ValidateFQBN(req.FQBN); err != nil {
		return nil, err
	}
	if _, ok := allowedWarningsLevels[req.Warnings]; !ok {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid warnings level %q", req.Warnings),
			"Warnings level must be one of: none, default, more, all.",
		)
	}

	sketchAbs, err := a.guard.Resolve(req.SketchDir, fsguard.ResolveOpts{
		MustExist: true,
		MustBeDir: true,
		AllowRoot: true,
	})
	if err != nil {
		return nil, err
	}

	var buildAbs string
	if req.BuildPath == "" {
		buildAbs, err = fsguard.DefaultBuildPath(a.guard, sketchAbs)
		if err != nil {
			return nil, err
		}
	} else {
		buildAbs, err = a.guard.Resolve(req.BuildPath, fsguard.ResolveOpts{})
		if err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(sketchAbs, "-") {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("sketch path must not start with '-': %q", sketchAbs),
			"Provide a sketch directory path that does not begin with a hyphen.",
		)
	}
	if err := validateBuildPathSafety(sketchAbs, buildAbs); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(buildAbs, 0o755); err != nil {
		return nil, domain.WrapError(
			domain.ErrInternal,
			fmt.Sprintf("failed to create build directory %q", buildAbs),
			"Verify workspace write permissions.",
			err,
		)
	}

	args := []string{
		"compile",
		"--json",
		"--fqbn", req.FQBN,
		"--build-path", buildAbs,
	}
	if req.Warnings != "" {
		args = append(args, "--warnings", req.Warnings)
	}
	if req.Clean {
		args = append(args, "--clean")
	}
	if req.ExportBinaries {
		args = append(args, "--export-binaries")
	}
	args = append(args, sketchAbs)

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultCompileTimeout
	}

	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           args,
		Dir:            owningRoot(a.guard, sketchAbs),
		Timeout:        timeout,
		MaxStdoutBytes: defaultBuildOutputCap,
		MaxStderrBytes: defaultBuildOutputCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli compile"); err != nil {
		return nil, err
	}

	var raw compileJSONPayload
	unmarshalErr := json.Unmarshal(res.Stdout, &raw)
	if unmarshalErr != nil {
		if res.ExitCode != 0 {
			code, hint, extra := classifyCompileError(req.FQBN, "", "", string(res.Stdout), string(res.Stderr))
			if hint == "" {
				hint = "Inspect stderr/stdout details for compiler or core installation errors."
			}
			details := map[string]any{
				"fqbn":       req.FQBN,
				"build_path": buildAbs,
				"exit_code":  res.ExitCode,
			}
			for k, v := range extra {
				details[k] = v
			}
			return nil, domain.NewError(
				code,
				fmt.Sprintf("sketch compilation failed (exit code %d)", res.ExitCode),
				hint,
			).WithDetails(setBoundedDetails(details, map[string]string{
				"stdout": string(res.Stdout),
				"stderr": string(res.Stderr),
			}))
		}
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli compile JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			unmarshalErr,
		)
	}

	if res.ExitCode != 0 || !raw.Success || raw.Error != "" {
		code, hint, extra := classifyCompileError(req.FQBN, raw.Error, raw.CompilerErr, raw.CompilerOut, string(res.Stderr))
		if hint == "" {
			hint = "Inspect compiler_err diagnostics and fix the sketch or board configuration errors."
		}
		details := map[string]any{
			"fqbn":       req.FQBN,
			"sketch_dir": sketchAbs,
			"build_path": buildAbs,
			"exit_code":  res.ExitCode,
			"error":      raw.Error,
		}
		for k, v := range extra {
			details[k] = v
		}
		return nil, domain.NewError(
			code,
			firstNonEmpty(raw.Error, fmt.Sprintf("sketch compilation failed (exit code %d)", res.ExitCode)),
			hint,
		).WithDetails(setBoundedDetails(details, map[string]string{
			"compiler_out": raw.CompilerOut,
			"compiler_err": raw.CompilerErr,
			"stderr":       string(res.Stderr),
		}))
	}

	props := map[string]string(raw.BuilderResult.BuildProperties)
	sections := make([]SectionSize, 0, len(raw.BuilderResult.ExecutableSectionsSize))
	for _, s := range raw.BuilderResult.ExecutableSectionsSize {
		sections = append(sections, SectionSize{
			Name:    s.Name,
			Size:    s.Size,
			MaxSize: s.MaxSize,
		})
	}

	return &CompileResult{
		Success:         true,
		FQBN:            req.FQBN,
		SketchDir:       sketchAbs,
		BuildPath:       buildAbs,
		CompilerOut:     raw.CompilerOut,
		CompilerErr:     raw.CompilerErr,
		Sections:        sections,
		BuildProperties: props,
		CompilerPath:    strings.TrimSpace(props["compiler.path"]),
		Duration:        res.Duration,
	}, nil
}

// Upload validates FQBN, port, and workspace-confined paths, runs `arduino-cli upload --json`,
// and classifies serial port access/lock errors into ErrPortAccessDenied.
func (a *CLIAdapter) Upload(ctx context.Context, req UploadRequest) (*UploadResult, error) {
	if err := a.ensureReady(true); err != nil {
		return nil, err
	}
	if err := fsguard.ValidateFQBN(req.FQBN); err != nil {
		return nil, err
	}
	if err := fsguard.ValidatePort(req.Port); err != nil {
		return nil, err
	}
	if req.InputDir == "" && req.SketchDir == "" {
		return nil, domain.NewError(
			domain.ErrValidation,
			"upload requires either sketch_dir or input_dir",
			"Provide sketch_dir or a compiled input_dir inside the workspace.",
		)
	}

	var inputAbs, sketchAbs string
	var err error
	if req.InputDir != "" {
		inputAbs, err = a.guard.Resolve(req.InputDir, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
		})
		if err != nil {
			return nil, err
		}
	}
	if req.SketchDir != "" {
		sketchAbs, err = a.guard.Resolve(req.SketchDir, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
			AllowRoot: true,
		})
		if err != nil {
			return nil, err
		}
	}

	args := []string{
		"upload",
		"--json",
		"--fqbn", req.FQBN,
		"--port", req.Port,
	}
	if inputAbs != "" {
		args = append(args, "--input-dir", inputAbs)
	}
	if req.Verify {
		args = append(args, "--verify")
	}
	if sketchAbs != "" {
		args = append(args, sketchAbs)
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultUploadTimeout
	}

	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           args,
		Dir:            owningRoot(a.guard, sketchAbs),
		Timeout:        timeout,
		MaxStdoutBytes: defaultBuildOutputCap,
		MaxStderrBytes: defaultBuildOutputCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli upload"); err != nil {
		return nil, err
	}

	var raw uploadJSONPayload
	trimmed := bytes.TrimSpace(res.Stdout)
	if len(trimmed) > 0 {
		if unmarshalErr := json.Unmarshal(trimmed, &raw); unmarshalErr != nil {
			if res.ExitCode == 0 {
				return nil, domain.WrapError(
					domain.ErrParseJSON,
					"failed to parse arduino-cli upload JSON output",
					"Ensure arduino-cli >= 1.0 is installed.",
					unmarshalErr,
				)
			}
		}
	}

	combinedStdout := firstNonEmpty(raw.Stdout, string(res.Stdout))
	combinedStderr := firstNonEmpty(raw.Stderr, string(res.Stderr))

	if res.ExitCode != 0 || raw.Error != "" {
		details := setBoundedDetails(map[string]any{
			"fqbn":      req.FQBN,
			"port":      req.Port,
			"exit_code": res.ExitCode,
			"error":     raw.Error,
		}, map[string]string{
			"stdout": combinedStdout,
			"stderr": combinedStderr,
		})
		if isPortAccessDenied(raw.Error, combinedStderr, combinedStdout, string(res.Stderr)) {
			return nil, domain.NewError(
				domain.ErrPortAccessDenied,
				fmt.Sprintf("access denied or port busy while uploading to %s", req.Port),
				"Close any other serial monitor or IDE (e.g., Arduino IDE Serial Monitor, PuTTY, PlatformIO) holding the port, verify USB cable/driver permissions, and retry. arduino-mcp will not automatically terminate external OS processes.",
			).WithDetails(details)
		}
		return nil, domain.NewError(
			domain.ErrUploadFailed,
			firstNonEmpty(raw.Error, fmt.Sprintf("firmware upload to %s failed (exit code %d)", req.Port, res.ExitCode)),
			"Verify the board is connected, in bootloader mode if required, and that the selected FQBN and port are correct.",
		).WithDetails(details)
	}

	return &UploadResult{
		Success:           true,
		FQBN:              req.FQBN,
		Port:              req.Port,
		UpdatedUploadPort: raw.UpdatedUploadPort.Address,
		Stdout:            raw.Stdout,
		Stderr:            raw.Stderr,
		Duration:          res.Duration,
	}, nil
}

// BoardListAll queries `arduino-cli board listall --json` and returns compact sorted board summaries.
func (a *CLIAdapter) BoardListAll(ctx context.Context, req BoardListAllRequest) ([]BoardSummary, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	query, err := validateOptionalBoardQuery(req.Query)
	if err != nil {
		return nil, err
	}
	args := []string{"board", "listall", "--json"}
	if req.ShowHidden {
		args = append(args, "--show-hidden")
	}
	if query != "" {
		args = append(args, query)
	}
	spec := execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           args,
		Timeout:        defaultBoardListAllTimeout,
		MaxStdoutBytes: defaultBoardListAllCap,
		MaxStderrBytes: defaultMetadataCap,
	}

	var (
		res      execx.CommandResult
		boards   []BoardSummary
		parseErr error
	)
	if sr, ok := a.runner.(execx.StreamingCommandRunner); ok {
		res, err = sr.RunStream(ctx, spec, func(r io.Reader) error {
			boards, parseErr = parseBoardListAllStream(r)
			return parseErr
		})
	} else {
		res, err = a.runner.Run(ctx, spec)
		if err == nil && !res.StdoutTruncated && res.ExitCode == 0 {
			boards, parseErr = parseBoardListAllStream(bytes.NewReader(res.Stdout))
		}
	}
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli board listall"); err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, domain.NewError(
			domain.ErrInternal,
			fmt.Sprintf("arduino-cli board listall exited with status %d", res.ExitCode),
			"Verify your arduino-cli installation and board package index.",
		).WithDetails(commandFailureDetails(res))
	}
	if parseErr != nil {
		return nil, parseErr
	}
	return boards, nil
}

// parseBoardListAllStream decodes `arduino-cli board listall --json` incrementally
// so redundant nested `platform.release.boards` arrays are skipped without buffering
// the full stdout payload in memory.
func parseBoardListAllStream(r io.Reader) ([]BoardSummary, error) {
	type rawBoardEntry struct {
		Name     string `json:"name"`
		FQBN     string `json:"fqbn"`
		Hidden   bool   `json:"hidden"`
		Platform struct {
			Metadata struct {
				ID         string `json:"id"`
				Maintainer string `json:"maintainer"`
			} `json:"metadata"`
			Release struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"release"`
		} `json:"platform"`
	}

	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli board listall JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			err,
		)
	}
	if delim, ok := tok.(json.Delim); ok && delim == '[' {
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"incompatible arduino-cli v0.x board listall JSON shape (top-level array)",
			"Upgrade to arduino-cli >= 1.0.",
		)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli board listall JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
		)
	}

	boards := make([]BoardSummary, 0)
	for dec.More() {
		keyTok, keyErr := dec.Token()
		if keyErr != nil {
			return nil, domain.WrapError(
				domain.ErrParseJSON,
				"failed to parse arduino-cli board listall JSON output",
				"Ensure arduino-cli >= 1.0 is installed.",
				keyErr,
			)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, domain.NewError(
				domain.ErrParseJSON,
				"failed to parse arduino-cli board listall JSON output",
				"Ensure arduino-cli >= 1.0 is installed.",
			)
		}
		if key != "boards" {
			if skipErr := skipJSONValue(dec); skipErr != nil {
				return nil, domain.WrapError(
					domain.ErrParseJSON,
					"failed to parse arduino-cli board listall JSON output",
					"Ensure arduino-cli >= 1.0 is installed.",
					skipErr,
				)
			}
			continue
		}

		boards = boards[:0]
		valTok, valErr := dec.Token()
		if valErr != nil {
			return nil, domain.WrapError(
				domain.ErrParseJSON,
				"failed to parse arduino-cli board listall JSON output",
				"Ensure arduino-cli >= 1.0 is installed.",
				valErr,
			)
		}
		if valTok == nil {
			continue
		}
		if delim, ok := valTok.(json.Delim); !ok || delim != '[' {
			return nil, domain.NewError(
				domain.ErrParseJSON,
				"failed to parse arduino-cli board listall JSON output",
				"Ensure arduino-cli >= 1.0 is installed.",
			)
		}
		for dec.More() {
			if len(boards) >= maxBoardListAllEntries {
				return nil, domain.NewError(
					domain.ErrOutputTruncated,
					fmt.Sprintf("arduino-cli board listall returned more than %d boards", maxBoardListAllEntries),
					"Filter results using the query parameter or inspect installed board packages.",
				)
			}
			var b rawBoardEntry
			if decErr := dec.Decode(&b); decErr != nil {
				return nil, domain.WrapError(
					domain.ErrParseJSON,
					"failed to parse arduino-cli board listall JSON output",
					"Ensure arduino-cli >= 1.0 is installed.",
					decErr,
				)
			}
			boards = append(boards, BoardSummary{
				Name:            b.Name,
				FQBN:            b.FQBN,
				PlatformID:      b.Platform.Metadata.ID,
				PlatformName:    b.Platform.Release.Name,
				PlatformVersion: b.Platform.Release.Version,
				Maintainer:      b.Platform.Metadata.Maintainer,
				Hidden:          b.Hidden,
			})
		}
		endArrTok, endArrErr := dec.Token()
		if endArrErr != nil {
			return nil, domain.WrapError(
				domain.ErrParseJSON,
				"failed to parse arduino-cli board listall JSON output",
				"Ensure arduino-cli >= 1.0 is installed.",
				endArrErr,
			)
		}
		if delim, ok := endArrTok.(json.Delim); !ok || delim != ']' {
			return nil, domain.NewError(
				domain.ErrParseJSON,
				"failed to parse arduino-cli board listall JSON output",
				"Ensure arduino-cli >= 1.0 is installed.",
			)
		}
	}

	endObjTok, endObjErr := dec.Token()
	if endObjErr != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli board listall JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			endObjErr,
		)
	}
	if delim, ok := endObjTok.(json.Delim); !ok || delim != '}' {
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli board listall JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
		)
	}

	// Ensure no unexpected trailing non-whitespace tokens follow the top-level object.
	if _, trailErr := dec.Token(); trailErr != io.EOF {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"unexpected trailing data in arduino-cli board listall JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			trailErr,
		)
	}

	sort.Slice(boards, func(i, j int) bool {
		if boards[i].FQBN != boards[j].FQBN {
			return boards[i].FQBN < boards[j].FQBN
		}
		return boards[i].Name < boards[j].Name
	})
	return boards, nil
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if delim != '{' && delim != '[' {
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
	stack := []json.Delim{delim}
	for len(stack) > 0 {
		tok, err = dec.Token()
		if err != nil {
			return err
		}
		d, isDelim := tok.(json.Delim)
		if !isDelim {
			continue
		}
		switch d {
		case '{', '[':
			stack = append(stack, d)
		case '}', ']':
			want := json.Delim('{')
			if d == ']' {
				want = '['
			}
			if stack[len(stack)-1] != want {
				return fmt.Errorf("mismatched JSON delimiter %q", d)
			}
			stack = stack[:len(stack)-1]
		}
	}
	return nil
}

// BoardDetails queries `arduino-cli board details --json -b <fqbn>` and returns compact board metadata.
func (a *CLIAdapter) BoardDetails(ctx context.Context, fqbn string) (*BoardDetails, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	if err := fsguard.ValidateFQBN(fqbn); err != nil {
		return nil, err
	}
	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           []string{"board", "details", "--json", "-b", fqbn},
		Timeout:        defaultMetadataTimeout,
		MaxStdoutBytes: defaultBuildOutputCap,
		MaxStderrBytes: defaultMetadataCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli board details"); err != nil {
		return nil, err
	}
	jsonErr := extractJSONError(res.Stdout)
	if res.ExitCode != 0 || jsonErr != "" {
		joined := strings.Join([]string{jsonErr, string(res.Stdout), string(res.Stderr)}, "\n")
		details := setBoundedDetails(map[string]any{
			"fqbn":      fqbn,
			"exit_code": res.ExitCode,
			"error":     jsonErr,
		}, map[string]string{
			"stdout": string(res.Stdout),
			"stderr": string(res.Stderr),
		})
		if m := coreNotFoundWithIDRe.FindStringSubmatch(joined); len(m) == 2 {
			code, hint, extra := buildCoreNotInstalledError(deriveCoreID(m[1], fqbn))
			for k, v := range extra {
				details[k] = v
			}
			return nil, domain.NewError(
				code,
				firstNonEmpty(jsonErr, fmt.Sprintf("board core for %q is not installed", fqbn)),
				hint,
			).WithDetails(details)
		}
		if coreNotInstalledBareRe.MatchString(joined) {
			code, hint, extra := buildCoreNotInstalledError(deriveCoreID("", fqbn))
			for k, v := range extra {
				details[k] = v
			}
			return nil, domain.NewError(
				code,
				firstNonEmpty(jsonErr, fmt.Sprintf("board core for %q is not installed", fqbn)),
				hint,
			).WithDetails(details)
		}
		return nil, domain.NewError(
			domain.ErrInternal,
			firstNonEmpty(jsonErr, fmt.Sprintf("arduino-cli board details exited with status %d", res.ExitCode)),
			"Verify the FQBN exists in an installed board core.",
		).WithDetails(details)
	}

	var raw struct {
		FQBN         string `json:"fqbn"`
		Name         string `json:"name"`
		Version      string `json:"version"`
		PropertiesID string `json:"properties_id"`
		Official     bool   `json:"official"`
		Package      struct {
			Name       string `json:"name"`
			Maintainer string `json:"maintainer"`
		} `json:"package"`
		Platform struct {
			Architecture string `json:"architecture"`
			Name         string `json:"name"`
		} `json:"platform"`
		ConfigOptions []BoardConfigOption `json:"config_options"`
		Programmers   []BoardProgrammer   `json:"programmers"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(res.Stdout), &raw); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli board details JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			err,
		)
	}
	return &BoardDetails{
		FQBN:              firstNonEmpty(raw.FQBN, fqbn),
		Name:              raw.Name,
		Version:           raw.Version,
		PropertiesID:      raw.PropertiesID,
		Official:          raw.Official,
		PackageName:       raw.Package.Name,
		PackageMaintainer: raw.Package.Maintainer,
		PlatformArch:      raw.Platform.Architecture,
		PlatformName:      raw.Platform.Name,
		ConfigOptions:     raw.ConfigOptions,
		Programmers:       raw.Programmers,
	}, nil
}

// CoreInstall installs an Arduino board core with strict spec validation and forced safe environment.
func (a *CLIAdapter) CoreInstall(ctx context.Context, req CoreInstallRequest) (*CoreInstallResult, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	if err := fsguard.ValidateCoreSpec(req.CoreSpec); err != nil {
		return nil, err
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultCoreInstallTimeout
	}
	var totalDuration time.Duration
	if req.UpdateIndex {
		updRes, err := a.runGuardedLifecycleCmd(ctx, []string{"core", "update-index", "--json"}, timeout, "arduino-cli core update-index", "update_index", "core_spec", req.CoreSpec)
		if err != nil {
			return nil, err
		}
		totalDuration += updRes.Duration
	}
	instRes, err := a.runGuardedLifecycleCmd(ctx, []string{"core", "install", "--json", req.CoreSpec}, timeout, "arduino-cli core install", "install", "core_spec", req.CoreSpec)
	if err != nil {
		return nil, err
	}
	totalDuration += instRes.Duration
	return &CoreInstallResult{
		CoreSpec:     req.CoreSpec,
		UpdatedIndex: req.UpdateIndex,
		Output:       strings.TrimSpace(string(instRes.Stdout)),
		Stderr:       strings.TrimSpace(string(instRes.Stderr)),
		Duration:     totalDuration,
	}, nil
}

// LibList queries `arduino-cli lib list --json` and returns sorted installed libraries.
func (a *CLIAdapter) LibList(ctx context.Context, req LibListRequest) ([]InstalledLibrary, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	if req.FQBN != "" {
		if err := fsguard.ValidateFQBN(req.FQBN); err != nil {
			return nil, err
		}
	}
	args := []string{"lib", "list", "--json"}
	if req.All {
		args = append(args, "--all")
	}
	if req.Updatable {
		args = append(args, "--updatable")
	}
	if req.FQBN != "" {
		args = append(args, "-b", req.FQBN)
	}
	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           args,
		Timeout:        defaultMetadataTimeout,
		MaxStdoutBytes: defaultBuildOutputCap,
		MaxStderrBytes: defaultMetadataCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli lib list"); err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, domain.NewError(
			domain.ErrInternal,
			fmt.Sprintf("arduino-cli lib list exited with status %d", res.ExitCode),
			"Verify your arduino-cli installation and library directory.",
		).WithDetails(commandFailureDetails(res))
	}
	trimmed := bytes.TrimSpace(res.Stdout)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"incompatible arduino-cli v0.x lib list JSON shape (top-level array)",
			"Upgrade to arduino-cli >= 1.0.",
		)
	}
	var payload struct {
		InstalledLibraries []struct {
			Library InstalledLibrary `json:"library"`
		} `json:"installed_libraries"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli lib list JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			err,
		)
	}
	libs := make([]InstalledLibrary, 0, len(payload.InstalledLibraries))
	for _, entry := range payload.InstalledLibraries {
		libs = append(libs, entry.Library)
	}
	sort.Slice(libs, func(i, j int) bool {
		if libs[i].Name != libs[j].Name {
			return libs[i].Name < libs[j].Name
		}
		if libs[i].Version != libs[j].Version {
			return libs[i].Version < libs[j].Version
		}
		return libs[i].Location < libs[j].Location
	})
	return libs, nil
}

// LibSearch searches the Arduino Library Index with tokenized terms and bounded output.
func (a *CLIAdapter) LibSearch(ctx context.Context, req LibSearchRequest) (*LibSearchResult, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	tokens, err := fsguard.ParseSearchQuery(req.Query)
	if err != nil {
		return nil, err
	}
	limit := req.Limit
	if limit == 0 {
		limit = defaultLibSearchLimit
	} else if limit < 0 || limit > maxLibSearchLimit {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("lib search limit must be between 1 and %d (got %d)", maxLibSearchLimit, limit),
			"Provide a limit between 1 and 100, or omit for the default (25).",
		)
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultLibSearchTimeout
	}
	args := make([]string, 0, 4+len(tokens))
	args = append(args, "lib", "search", "--json", "--omit-releases-details")
	args = append(args, tokens...)
	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           args,
		Timeout:        timeout,
		MaxStdoutBytes: defaultLibSearchCap,
		MaxStderrBytes: defaultMetadataCap,
	})
	if err != nil {
		return nil, err
	}
	if err := checkTruncation(res, "arduino-cli lib search"); err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, domain.NewError(
			domain.ErrInternal,
			fmt.Sprintf("arduino-cli lib search exited with status %d", res.ExitCode),
			"Verify network access and the Arduino Library Index.",
		).WithDetails(commandFailureDetails(res))
	}
	trimmed := bytes.TrimSpace(res.Stdout)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return nil, domain.NewError(
			domain.ErrParseJSON,
			"incompatible arduino-cli v0.x lib search JSON shape (top-level array)",
			"Upgrade to arduino-cli >= 1.0.",
		)
	}
	var payload struct {
		Libraries []struct {
			Name   string `json:"name"`
			Latest struct {
				Version       string   `json:"version"`
				Author        string   `json:"author"`
				Maintainer    string   `json:"maintainer"`
				Sentence      string   `json:"sentence"`
				Category      string   `json:"category"`
				Architectures []string `json:"architectures"`
				Website       string   `json:"website"`
				License       string   `json:"license"`
			} `json:"latest"`
			AvailableVersions []string `json:"available_versions"`
		} `json:"libraries"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, domain.WrapError(
			domain.ErrParseJSON,
			"failed to parse arduino-cli lib search JSON output",
			"Ensure arduino-cli >= 1.0 is installed.",
			err,
		)
	}
	total := len(payload.Libraries)
	truncated := total > limit
	count := total
	if count > limit {
		count = limit
	}
	hits := make([]LibrarySearchHit, 0, count)
	for i := 0; i < count; i++ {
		lib := payload.Libraries[i]
		hits = append(hits, LibrarySearchHit{
			Name:                   lib.Name,
			LatestVersion:          lib.Latest.Version,
			Author:                 lib.Latest.Author,
			Maintainer:             lib.Latest.Maintainer,
			Sentence:               lib.Latest.Sentence,
			Category:               lib.Latest.Category,
			Architectures:          lib.Latest.Architectures,
			Website:                lib.Latest.Website,
			License:                lib.Latest.License,
			AvailableVersionsCount: len(lib.AvailableVersions),
		})
	}
	return &LibSearchResult{
		Query:        strings.Join(tokens, " "),
		TotalMatches: total,
		Returned:     len(hits),
		Truncated:    truncated,
		Libraries:    hits,
	}, nil
}

// LibInstall installs a library from the Arduino Library Index with strict validation and forced safe environment.
func (a *CLIAdapter) LibInstall(ctx context.Context, req LibInstallRequest) (*LibInstallResult, error) {
	if err := a.ensureReady(false); err != nil {
		return nil, err
	}
	if err := fsguard.ValidateLibrarySpec(req.LibrarySpec); err != nil {
		return nil, err
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultLibInstallTimeout
	}
	var totalDuration time.Duration
	if req.UpdateIndex {
		updRes, err := a.runGuardedLifecycleCmd(ctx, []string{"lib", "update-index", "--json"}, timeout, "arduino-cli lib update-index", "update_index", "library_spec", req.LibrarySpec)
		if err != nil {
			return nil, err
		}
		totalDuration += updRes.Duration
	}
	args := []string{"lib", "install", "--json"}
	if req.NoDeps {
		args = append(args, "--no-deps")
	}
	args = append(args, req.LibrarySpec)
	instRes, err := a.runGuardedLifecycleCmd(ctx, args, timeout, "arduino-cli lib install", "install", "library_spec", req.LibrarySpec)
	if err != nil {
		return nil, err
	}
	totalDuration += instRes.Duration
	return &LibInstallResult{
		LibrarySpec:  req.LibrarySpec,
		UpdatedIndex: req.UpdateIndex,
		NoDeps:       req.NoDeps,
		Output:       strings.TrimSpace(string(instRes.Stdout)),
		Stderr:       strings.TrimSpace(string(instRes.Stderr)),
		Duration:     totalDuration,
	}, nil
}

func (a *CLIAdapter) runGuardedLifecycleCmd(ctx context.Context, args []string, timeout time.Duration, op, step, specKey, specVal string) (execx.CommandResult, error) {
	res, err := a.runner.Run(ctx, execx.CommandSpec{
		Binary:         a.binaryPath,
		Args:           args,
		Timeout:        timeout,
		MaxStdoutBytes: defaultBuildOutputCap,
		MaxStderrBytes: defaultBuildOutputCap,
		EnvOverrides:   map[string]string{unsafeInstallEnvKey: "false"},
	})
	if err != nil {
		return execx.CommandResult{}, err
	}
	if err := checkTruncation(res, op); err != nil {
		return execx.CommandResult{}, err
	}
	jsonErr := extractJSONError(res.Stdout)
	if res.ExitCode != 0 || jsonErr != "" {
		details := setBoundedDetails(map[string]any{
			"step":      step,
			specKey:     specVal,
			"exit_code": res.ExitCode,
			"error":     jsonErr,
		}, map[string]string{
			"stdout": string(res.Stdout),
			"stderr": string(res.Stderr),
		})
		return execx.CommandResult{}, domain.NewError(
			domain.ErrInstallFailed,
			firstNonEmpty(jsonErr, fmt.Sprintf("%s failed (exit code %d)", op, res.ExitCode)),
			"Verify the package identifier, network connectivity, and package index availability.",
		).WithDetails(details)
	}
	return res, nil
}

func validateOptionalBoardQuery(query string) (string, error) {
	for i := 0; i < len(query); i++ {
		if query[i] < 0x20 || query[i] == 0x7f {
			return "", domain.NewError(
				domain.ErrValidation,
				"board listall query must not contain control characters",
				"Provide a plain-text board filter up to 128 characters.",
			)
		}
	}
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > maxBoardQueryLength {
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("board listall query exceeds maximum length of %d characters", maxBoardQueryLength),
			"Provide a shorter board filter.",
		)
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", domain.NewError(
			domain.ErrValidation,
			"board listall query must not start with '-'",
			"Remove leading hyphens from the board filter.",
		)
	}
	return trimmed, nil
}

func extractJSONError(stdout []byte) string {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.Error)
}

func (a *CLIAdapter) ensureReady(requireGuard bool) error {
	if a.runner == nil {
		return domain.NewError(domain.ErrInternal, "command runner is not configured", "")
	}
	if requireGuard && a.guard == nil {
		return domain.NewError(domain.ErrInternal, "workspace path guard is not configured", "")
	}
	return nil
}

func checkTruncation(res execx.CommandResult, op string) error {
	if res.StdoutTruncated {
		return domain.NewError(
			domain.ErrOutputTruncated,
			fmt.Sprintf("%s JSON stdout exceeded capture buffer limit and was truncated", op),
			"Reduce verbose compiler warnings or inspect build configuration to keep JSON output within safe memory bounds.",
		)
	}
	return nil
}

func isPortAccessDenied(parts ...string) bool {
	joined := strings.ToLower(strings.Join(parts, "\n"))
	for _, pat := range portAccessDeniedPatterns {
		if strings.Contains(joined, pat) {
			return true
		}
	}
	return false
}

func classifyCompileError(fqbn, rawErr, compilerErr, compilerOut, stderr string) (domain.ErrorCode, string, map[string]any) {
	joined := strings.Join([]string{rawErr, compilerErr, compilerOut, stderr}, "\n")

	if m := coreNotFoundWithIDRe.FindStringSubmatch(joined); len(m) == 2 {
		coreID := deriveCoreID(m[1], fqbn)
		return buildCoreNotInstalledError(coreID)
	}
	if coreNotInstalledBareRe.MatchString(joined) {
		coreID := deriveCoreID("", fqbn)
		return buildCoreNotInstalledError(coreID)
	}

	header := ""
	if m := gccMissingHeaderRe.FindStringSubmatch(joined); len(m) == 2 {
		header = m[1]
	} else if m := clangMissingHeaderRe.FindStringSubmatch(joined); len(m) == 2 {
		header = m[1]
	}
	if header != "" {
		if len(header) > maxMissingHeaderBytes {
			end := maxMissingHeaderBytes
			for end > 0 && !utf8.RuneStart(header[end]) {
				end--
			}
			header = header[:end]
		}
		term := sanitizeLibrarySearchTerm(header)
		if term == "" {
			term = "<library>"
		}
		hint := fmt.Sprintf(
			"Header %q was not found. Search and install the library with: `arduino-cli lib search %s` then `arduino-cli lib install \"<Library Name>\"`.",
			header,
			term,
		)
		return domain.ErrLibraryMissing, hint, map[string]any{
			"missing_header": header,
		}
	}

	return domain.ErrCompileFailed, "", nil
}

func buildCoreNotInstalledError(coreID string) (domain.ErrorCode, string, map[string]any) {
	if coreID != "" {
		hint := fmt.Sprintf("Install the missing board core with: `arduino-cli core update-index && arduino-cli core install %s`", coreID)
		return domain.ErrCoreNotInstalled, hint, map[string]any{
			"missing_core": coreID,
		}
	}
	return domain.ErrCoreNotInstalled, "Install the missing board core with: `arduino-cli core update-index && arduino-cli core install`", nil
}

func deriveCoreID(captured, fqbn string) string {
	c := strings.TrimSpace(captured)
	if coreIDRegex.MatchString(c) {
		return c
	}
	parts := strings.Split(strings.TrimSpace(fqbn), ":")
	if len(parts) >= 2 {
		candidate := parts[0] + ":" + parts[1]
		if coreIDRegex.MatchString(candidate) {
			return candidate
		}
	}
	return ""
}

func sanitizeLibrarySearchTerm(header string) string {
	base := header
	if idx := strings.LastIndexAny(base, `/\`); idx >= 0 {
		base = base[idx+1:]
	}
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, ".hpp") {
		base = base[:len(base)-4]
	} else if strings.HasSuffix(lower, ".h") {
		base = base[:len(base)-2]
	}
	var sb strings.Builder
	sb.Grow(len(base))
	for i := 0; i < len(base); i++ {
		ch := base[i]
		if (ch >= 'a' && ch <= 'z') ||
			(ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') ||
			ch == '.' || ch == '_' || ch == ' ' || ch == '-' {
			sb.WriteByte(ch)
		}
	}
	return strings.TrimSpace(sb.String())
}

func commandFailureDetails(res execx.CommandResult) map[string]any {
	return setBoundedDetails(map[string]any{
		"exit_code":        res.ExitCode,
		"stdout_truncated": res.StdoutTruncated,
		"stderr_truncated": res.StderrTruncated,
	}, map[string]string{
		"stdout": string(res.Stdout),
		"stderr": string(res.Stderr),
	})
}

func validateBuildPathSafety(sketchAbs, buildAbs string) error {
	if isSameOrAncestorPath(buildAbs, sketchAbs) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("build_path %q must not equal or contain sketch directory %q", buildAbs, sketchAbs),
			"Choose a dedicated build directory separate from (and not an ancestor of) the sketch folder.",
		)
	}
	if hasGitSegment(buildAbs) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("build_path %q must not target a .git directory", buildAbs),
			"Choose a build directory outside .git metadata.",
		)
	}
	if fi, err := os.Stat(buildAbs); err == nil && !fi.IsDir() {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("build_path %q exists and is not a directory", buildAbs),
			"Choose a directory path for build_path.",
		)
	}
	return nil
}

func isSameOrAncestorPath(candidate, target string) bool {
	c := filepath.Clean(candidate)
	t := filepath.Clean(target)
	if runtime.GOOS == "windows" {
		c = strings.ToLower(c)
		t = strings.ToLower(t)
	}
	if c == t {
		return true
	}
	sep := string(os.PathSeparator)
	if !strings.HasSuffix(c, sep) {
		c += sep
	}
	return strings.HasPrefix(t, c)
}

func hasGitSegment(p string) bool {
	for _, seg := range strings.FieldsFunc(filepath.ToSlash(filepath.Clean(p)), func(r rune) bool { return r == '/' }) {
		if runtime.GOOS == "windows" {
			if strings.EqualFold(seg, ".git") {
				return true
			}
		} else if seg == ".git" {
			return true
		}
	}
	return false
}

func setBoundedDetails(dst map[string]any, fields map[string]string) map[string]any {
	for k, v := range fields {
		bounded, truncated := boundDetailHeadTail(v, maxErrorDetailBytes)
		dst[k] = bounded
		if truncated {
			dst[k+"_details_truncated"] = true
		}
	}
	return dst
}

// boundDetailHeadTail bounds s to at most maxBytes while preserving ~60% head
// (root-cause C++ errors) and ~40% tail (summary lines) separated by an explicit
// byte-count truncation marker. Both cut points snap to UTF-8 rune boundaries first,
// then best-effort newline boundaries within 25% of each budget.
func boundDetailHeadTail(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	if len(s) <= maxBytes {
		return s, false
	}

	worstMarker := fmt.Sprintf("\n... [truncated %d bytes] ...\n", len(s))
	avail := maxBytes - len(worstMarker)
	if avail < 2 {
		end := maxBytes
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		return s[:end], true
	}

	headBudget := (avail * 60) / 100
	tailBudget := avail - headBudget

	headEnd := headBudget
	for headEnd > 0 && !utf8.RuneStart(s[headEnd]) {
		headEnd--
	}
	if headEnd > 0 && headEnd < len(s) && s[headEnd] != '\n' && s[headEnd-1] != '\n' {
		minHead := headEnd - headBudget/4
		if minHead < 1 {
			minHead = 1
		}
		if nl := strings.LastIndexByte(s[:headEnd], '\n'); nl >= minHead {
			headEnd = nl
		}
	} else if headEnd > 0 && s[headEnd-1] == '\n' {
		headEnd--
	}

	tailStart := len(s) - tailBudget
	if tailStart < headEnd {
		tailStart = headEnd
	}
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	if tailStart > 0 && tailStart < len(s) && s[tailStart-1] != '\n' {
		maxShift := tailBudget / 4
		limit := tailStart + maxShift
		if limit > len(s) {
			limit = len(s)
		}
		if nl := strings.IndexByte(s[tailStart:limit], '\n'); nl >= 0 {
			tailStart = tailStart + nl + 1
		}
	}

	omitted := tailStart - headEnd
	marker := fmt.Sprintf("\n... [truncated %d bytes] ...\n", omitted)
	return s[:headEnd] + marker + s[tailStart:], true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

type compileJSONPayload struct {
	Success       bool   `json:"success"`
	Error         string `json:"error"`
	CompilerOut   string `json:"compiler_out"`
	CompilerErr   string `json:"compiler_err"`
	BuilderResult struct {
		BuildPath              string `json:"build_path"`
		ExecutableSectionsSize []struct {
			Name    string `json:"name"`
			Size    int64  `json:"size"`
			MaxSize int64  `json:"max_size"`
		} `json:"executable_sections_size"`
		BuildProperties buildPropertiesMap `json:"build_properties"`
	} `json:"builder_result"`
}

type buildPropertiesMap map[string]string

func (m *buildPropertiesMap) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*m = nil
		return nil
	}
	if trimmed[0] == '[' {
		var list []string
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return err
		}
		out := make(map[string]string, len(list))
		for _, item := range list {
			if idx := strings.IndexByte(item, '='); idx > 0 {
				out[item[:idx]] = item[idx+1:]
			}
		}
		*m = out
		return nil
	}
	var obj map[string]string
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*m = obj
	return nil
}

type uploadJSONPayload struct {
	UpdatedUploadPort updatedUploadPortField `json:"updated_upload_port"`
	Stdout            string                 `json:"stdout"`
	Stderr            string                 `json:"stderr"`
	Error             string                 `json:"error"`
}

type updatedUploadPortField struct {
	Address string
}

func (u *updatedUploadPortField) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		u.Address = ""
		return nil
	}
	if trimmed[0] == '"' {
		return json.Unmarshal(trimmed, &u.Address)
	}
	var obj struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	u.Address = obj.Address
	return nil
}

func owningRoot(guard fsguard.PathGuard, absPath string) string {
	if guard == nil {
		return ""
	}
	if absPath != "" {
		if wr, ok := guard.(fsguard.WorkspaceResolver); ok {
			if owner, err := wr.OwningGuard(absPath); err == nil && owner != nil {
				return owner.Root()
			}
		}
	}
	return guard.Root()
}
