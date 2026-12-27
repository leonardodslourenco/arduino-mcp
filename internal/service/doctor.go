package service

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/crash"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
	"github.com/leonardodslourenco/arduino-mcp/internal/memreport"
	"github.com/leonardodslourenco/arduino-mcp/internal/serialmon"
)

const (
	maxCompileTimeoutSeconds = 600
	maxUploadTimeoutSeconds  = 300
	maxCrashTimeoutSeconds   = 60
	maxChipHintLength        = 64
	defaultSerialReadLimit   = 200
	maxSerialReadLimit       = 4096
)

// Deps supplies all injected subsystems to DoctorService.
type Deps struct {
	CLI                arduino.Client
	Artifacts          artifacts.ElfArtifactResolver
	Crash              crash.Decoder
	Serial             *serialmon.PortCoordinator
	Memory             *memreport.Reporter
	Workspace          *fsguard.WorkspaceGuard
	ExtraRoots         []*fsguard.ReadOnlyRootGuard
	Clock              domain.Clock
	Logger             *slog.Logger
	CLIBinary          string
	CLIDiscoverySource string
	MemConfig          memreport.Config
}

// DoctorService orchestrates M1-M3 and memreport operations behind a typed application facade.
type DoctorService struct {
	cli                arduino.Client
	artifacts          artifacts.ElfArtifactResolver
	crash              crash.Decoder
	serial             *serialmon.PortCoordinator
	memory             *memreport.Reporter
	workspace          *fsguard.WorkspaceGuard
	extraRoots         []*fsguard.ReadOnlyRootGuard
	clock              domain.Clock
	logger             *slog.Logger
	cliBinary          string
	cliDiscoverySource string
	memConfig          memreport.Config
}

// NewDoctorService validates dependencies and constructs a DoctorService.
func NewDoctorService(deps Deps) (*DoctorService, error) {
	if deps.CLI == nil {
		return nil, domain.NewError(domain.ErrValidation, "CLI client dependency is required", "")
	}
	if deps.Artifacts == nil {
		return nil, domain.NewError(domain.ErrValidation, "artifact resolver dependency is required", "")
	}
	if deps.Crash == nil {
		return nil, domain.NewError(domain.ErrValidation, "crash decoder dependency is required", "")
	}
	if deps.Serial == nil {
		return nil, domain.NewError(domain.ErrValidation, "serial coordinator dependency is required", "")
	}
	if deps.Memory == nil {
		return nil, domain.NewError(domain.ErrValidation, "memory reporter dependency is required", "")
	}
	if deps.Workspace == nil {
		return nil, domain.NewError(domain.ErrValidation, "workspace guard dependency is required", "")
	}
	memCfg, err := memreport.NormalizeConfig(deps.MemConfig)
	if err != nil {
		return nil, err
	}
	clk := deps.Clock
	if clk == nil {
		clk = domain.RealClock{}
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	cliBin := strings.TrimSpace(deps.CLIBinary)
	if cliBin == "" {
		cliBin = "arduino-cli"
	}
	roots := make([]*fsguard.ReadOnlyRootGuard, 0, len(deps.ExtraRoots))
	for _, r := range deps.ExtraRoots {
		if r != nil {
			roots = append(roots, r)
		}
	}
	return &DoctorService{
		cli:                deps.CLI,
		artifacts:          deps.Artifacts,
		crash:              deps.Crash,
		serial:             deps.Serial,
		memory:             deps.Memory,
		workspace:          deps.Workspace,
		extraRoots:         roots,
		clock:              clk,
		logger:             logger,
		cliBinary:          cliBin,
		cliDiscoverySource: strings.TrimSpace(deps.CLIDiscoverySource),
		memConfig:          memCfg,
	}, nil
}

// CloseAll cleanly shuts down all active serial monitoring sessions.
func (s *DoctorService) CloseAll(ctx context.Context) error {
	if s == nil || s.serial == nil {
		return nil
	}
	return s.serial.CloseAll(ctx)
}

// EnvironmentCheckInput configures doctor_environment_check.
type EnvironmentCheckInput struct{}

// ToolchainProbe reports whether an addr2line binary was found for a target architecture.
type ToolchainProbe struct {
	Arch          domain.Arch `json:"arch"`
	Found         bool        `json:"found"`
	Status        string      `json:"status"`
	Addr2LinePath string      `json:"addr2line_path,omitempty"`
	Source        string      `json:"source,omitempty"`
	Version       string      `json:"version,omitempty"`
	Hint          string      `json:"hint,omitempty"`
	Error         string      `json:"error,omitempty"`
}

// EnvironmentCheckOutput summarizes local Arduino environment readiness.
type EnvironmentCheckOutput struct {
	OK                 bool                    `json:"ok"`
	CLIBinary          string                  `json:"cli_binary"`
	CLIDiscoverySource string                  `json:"cli_discovery_source,omitempty"`
	CLIVersion         string                  `json:"cli_version,omitempty"`
	DataDir            string                  `json:"data_dir,omitempty"`
	WorkspaceRoot      string                  `json:"workspace_root"`
	ExtraBuildRoots    []string                `json:"extra_build_roots,omitempty"`
	ActiveSessions     int                     `json:"active_sessions"`
	InstalledCores     []arduino.InstalledCore `json:"installed_cores,omitempty"`
	ToolchainProbes    []ToolchainProbe        `json:"toolchain_probes"`
	Issues             []string                `json:"issues,omitempty"`
}

// DoctorEnvironmentCheck inspects arduino-cli, data directory, installed cores, workspace confinement,
// active serial sessions, and non-shell Arduino15/packages addr2line probes.
func (s *DoctorService) DoctorEnvironmentCheck(ctx context.Context, _ EnvironmentCheckInput) (*EnvironmentCheckOutput, error) {
	extraPaths := make([]string, 0, len(s.extraRoots))
	for _, r := range s.extraRoots {
		extraPaths = append(extraPaths, r.Root())
	}

	activeCount := 0
	for _, st := range s.serial.ListStates() {
		if st.State != domain.PortStateClosed {
			activeCount++
		}
	}

	out := &EnvironmentCheckOutput{
		CLIBinary:          s.cliBinary,
		CLIDiscoverySource: s.cliDiscoverySource,
		WorkspaceRoot:      s.workspace.Root(),
		ExtraBuildRoots:    extraPaths,
		ActiveSessions:     activeCount,
	}

	var (
		ver      *arduino.VersionInfo
		verErr   error
		cfg      *arduino.ConfigDumpResult
		cfgErr   error
		cores    []arduino.InstalledCore
		coresErr error
		wg       sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		ver, verErr = s.cli.Version(ctx)
	}()
	go func() {
		defer wg.Done()
		cfg, cfgErr = s.cli.ConfigDump(ctx)
	}()
	go func() {
		defer wg.Done()
		cores, coresErr = s.cli.CoreList(ctx)
	}()
	wg.Wait()

	if verErr != nil {
		out.Issues = append(out.Issues, fmt.Sprintf("arduino-cli version check failed: %v", verErr))
	} else if ver != nil {
		out.CLIVersion = ver.VersionString
	}

	if cfgErr != nil {
		out.Issues = append(out.Issues, fmt.Sprintf("arduino-cli config dump failed: %v", cfgErr))
	} else if cfg != nil {
		out.DataDir = cfg.DataDir
	}

	if coresErr != nil {
		out.Issues = append(out.Issues, fmt.Sprintf("arduino-cli core list failed: %v", coresErr))
	} else if len(cores) > 0 {
		out.InstalledCores = cores
	}

	dataDirForProbe := out.DataDir
	tcResolver := crash.NewPackageToolchainResolver(crash.DataDirProviderFunc(func(context.Context) (string, error) {
		return dataDirForProbe, nil
	}))
	probedArches := []domain.Arch{
		domain.ArchESP32Xtensa,
		domain.ArchESP32RISCV,
		domain.ArchESP8266Xtensa,
	}
	out.ToolchainProbes = make([]ToolchainProbe, 0, len(probedArches))
	for _, arch := range probedArches {
		tc, err := tcResolver.Resolve(ctx, crash.ToolchainRequest{Arch: arch})
		out.ToolchainProbes = append(out.ToolchainProbes, classifyToolchainProbe(arch, tc, err))
	}

	out.OK = len(out.Issues) == 0
	return out, nil
}

func classifyToolchainProbe(arch domain.Arch, tc *crash.ToolchainResolution, err error) ToolchainProbe {
	probe := ToolchainProbe{Arch: arch}
	if err != nil {
		docErr, hasDocErr := domain.AsDoctorError(err)
		if domain.IsCode(err, domain.ErrToolchainNotFound) {
			probe.Status = "not_installed"
			if hasDocErr && strings.TrimSpace(docErr.Hint) != "" {
				probe.Hint = docErr.Hint
			} else {
				probe.Hint = fmt.Sprintf("Optional: install the board core providing %s addr2line if you debug crashes on this architecture.", arch)
			}
			return probe
		}
		probe.Status = "error"
		probe.Error = err.Error()
		if hasDocErr && strings.TrimSpace(docErr.Hint) != "" {
			probe.Hint = docErr.Hint
		}
		return probe
	}
	if tc != nil {
		probe.Found = true
		probe.Status = "found"
		probe.Addr2LinePath = tc.Addr2LinePath
		probe.Source = tc.Source
		probe.Version = tc.Version
		return probe
	}
	probe.Status = "not_installed"
	probe.Hint = fmt.Sprintf("Optional: install the board core providing %s addr2line if you debug crashes on this architecture.", arch)
	return probe
}

// BoardListInput configures board_list.
type BoardListInput struct{}

// EnrichedPort combines arduino-cli detected port metadata with serial coordinator state.
type EnrichedPort struct {
	Address          string                  `json:"address"`
	Label            string                  `json:"label,omitempty"`
	Protocol         string                  `json:"protocol,omitempty"`
	ProtocolLabel    string                  `json:"protocol_label,omitempty"`
	HardwareID       string                  `json:"hardware_id,omitempty"`
	Properties       map[string]string       `json:"properties,omitempty"`
	MatchingBoards   []arduino.MatchingBoard `json:"matching_boards,omitempty"`
	Detected         bool                    `json:"detected"`
	MonitorState     domain.PortState        `json:"monitor_state"`
	MonitorBaudRate  int                     `json:"monitor_baud_rate,omitempty"`
	MonitorEntries   int                     `json:"monitor_entries,omitempty"`
	MonitorLastError string                  `json:"monitor_last_error,omitempty"`
}

// BoardListOutput holds detected and active-monitored serial ports.
type BoardListOutput struct {
	Ports []EnrichedPort `json:"ports"`
}

// BoardList queries connected boards and enriches each entry with active monitor FSM state.
func (s *DoctorService) BoardList(ctx context.Context, _ BoardListInput) (*BoardListOutput, error) {
	detected, err := s.cli.BoardList(ctx)
	if err != nil {
		return nil, err
	}
	states := s.serial.ListStates()
	stateByKey := make(map[string]serialmon.PortStatus, len(states))
	for _, st := range states {
		stateByKey[st.NormalizedKey] = st
	}

	seen := make(map[string]struct{}, len(detected))
	ports := make([]EnrichedPort, 0, len(detected)+len(states))
	for _, dp := range detected {
		ep := EnrichedPort{
			Address:        dp.Address,
			Label:          dp.Label,
			Protocol:       dp.Protocol,
			ProtocolLabel:  dp.ProtocolLabel,
			HardwareID:     dp.HardwareID,
			Properties:     dp.Properties,
			MatchingBoards: dp.MatchingBoards,
			Detected:       true,
			MonitorState:   domain.PortStateClosed,
		}
		if key, kErr := fsguard.NormalizePortKey(dp.Address); kErr == nil {
			seen[key] = struct{}{}
			if st, ok := stateByKey[key]; ok {
				ep.MonitorState = st.State
				ep.MonitorBaudRate = st.BaudRate
				ep.MonitorEntries = st.Buffer.Entries
				ep.MonitorLastError = st.LastError
			}
		}
		ports = append(ports, ep)
	}

	for _, st := range states {
		if st.State == domain.PortStateClosed {
			continue
		}
		if _, ok := seen[st.NormalizedKey]; ok {
			continue
		}
		ports = append(ports, EnrichedPort{
			Address:          st.Port,
			Detected:         false,
			MonitorState:     st.State,
			MonitorBaudRate:  st.BaudRate,
			MonitorEntries:   st.Buffer.Entries,
			MonitorLastError: st.LastError,
		})
	}
	return &BoardListOutput{Ports: ports}, nil
}

// CompileInput configures sketch_compile.
type CompileInput struct {
	SketchPath     string `json:"sketch_path" jsonschema:"Workspace-confined path to the Arduino sketch directory"`
	FQBN           string `json:"fqbn" jsonschema:"Target board FQBN (vendor:arch:board[:options])"`
	BuildPath      string `json:"build_path,omitempty" jsonschema:"Optional workspace-confined build output directory"`
	ExportBinaries bool   `json:"export_binaries,omitempty" jsonschema:"Export compiled binaries alongside the sketch"`
	Warnings       string `json:"warnings,omitempty" jsonschema:"Compiler warnings level: none, default, more, or all"`
	Clean          bool   `json:"clean,omitempty" jsonschema:"Force clean rebuild before compiling"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional compile timeout in seconds (max 600)"`
}

// CompileOutput summarizes compilation, manifest recording, and Flash/RAM memory usage.
type CompileOutput struct {
	Success      bool                     `json:"success"`
	FQBN         string                   `json:"fqbn"`
	SketchPath   string                   `json:"sketch_path"`
	BuildPath    string                   `json:"build_path"`
	CompilerOut  string                   `json:"compiler_out,omitempty"`
	CompilerErr  string                   `json:"compiler_err,omitempty"`
	CompilerPath string                   `json:"compiler_path,omitempty"`
	DurationMS   int64                    `json:"duration_ms"`
	Manifest     *artifacts.BuildManifest `json:"manifest,omitempty"`
	Memory       *memreport.Snapshot      `json:"memory,omitempty"`
	Warnings     []string                 `json:"warnings,omitempty"`
}

// SketchCompile validates inputs, compiles a sketch, records the build manifest,
// and computes/persists the Flash/RAM memory snapshot.
func (s *DoctorService) SketchCompile(ctx context.Context, in CompileInput) (*CompileOutput, error) {
	return s.compileAndMeasure(ctx, in)
}

func (s *DoctorService) compileAndMeasure(ctx context.Context, in CompileInput) (*CompileOutput, error) {
	if err := fsguard.ValidateFQBN(in.FQBN); err != nil {
		return nil, err
	}
	timeout, err := validateTimeout(in.TimeoutSeconds, maxCompileTimeoutSeconds, "compile")
	if err != nil {
		return nil, err
	}

	sketchAbs, err := s.workspace.Resolve(in.SketchPath, fsguard.ResolveOpts{
		MustExist: true,
		MustBeDir: true,
		AllowRoot: true,
	})
	if err != nil {
		return nil, err
	}

	var buildAbs string
	if strings.TrimSpace(in.BuildPath) == "" {
		buildAbs, err = fsguard.DefaultBuildPath(s.workspace, sketchAbs)
		if err != nil {
			return nil, err
		}
	} else {
		buildAbs, err = s.workspace.Resolve(in.BuildPath, fsguard.ResolveOpts{})
		if err != nil {
			return nil, err
		}
	}
	if err := validateBuildPathSafety(sketchAbs, buildAbs); err != nil {
		return nil, err
	}

	res, err := s.cli.Compile(ctx, arduino.CompileRequest{
		SketchDir:      sketchAbs,
		FQBN:           in.FQBN,
		BuildPath:      buildAbs,
		ExportBinaries: in.ExportBinaries,
		Warnings:       in.Warnings,
		Clean:          in.Clean,
		Timeout:        timeout,
	})
	if err != nil {
		return nil, err
	}

	out := &CompileOutput{
		Success:      res.Success,
		FQBN:         res.FQBN,
		SketchPath:   res.SketchDir,
		BuildPath:    res.BuildPath,
		CompilerOut:  res.CompilerOut,
		CompilerErr:  res.CompilerErr,
		CompilerPath: res.CompilerPath,
		DurationMS:   res.Duration.Milliseconds(),
	}
	if !res.Success {
		return out, nil
	}

	manifest, manErr := s.artifacts.RecordManifest(ctx, artifacts.RecordManifestRequest{
		SketchDir:    res.SketchDir,
		BuildPath:    res.BuildPath,
		FQBN:         res.FQBN,
		CompilerPath: res.CompilerPath,
	})
	if manErr != nil {
		if domain.IsCode(manErr, domain.ErrWorkspaceEscape) {
			return nil, manErr
		}
		out.Warnings = append(out.Warnings, fmt.Sprintf("build manifest not recorded: %v", manErr))
	} else {
		out.Manifest = manifest
	}

	sections := make([]memreport.SectionSize, len(res.Sections))
	for i, sec := range res.Sections {
		sections[i] = memreport.SectionSize{
			Name:    sec.Name,
			Size:    sec.Size,
			MaxSize: sec.MaxSize,
		}
	}
	memSnap, memErr := s.memory.ComputeAndPersist(memreport.ComputeRequest{
		FQBN:        res.FQBN,
		BuildPath:   res.BuildPath,
		Sections:    sections,
		CompilerOut: res.CompilerOut,
		Config:      s.memConfig,
	})
	if memErr != nil {
		if domain.IsCode(memErr, domain.ErrWorkspaceEscape) {
			return nil, memErr
		}
		out.Warnings = append(out.Warnings, fmt.Sprintf("memory report not persisted: %v", memErr))
	} else {
		out.Memory = memSnap
	}

	return out, nil
}

// UploadInput configures sketch_upload.
type UploadInput struct {
	SketchPath     string `json:"sketch_path,omitempty" jsonschema:"Workspace-confined path to the sketch directory"`
	InputDir       string `json:"input_dir,omitempty" jsonschema:"Workspace-confined directory containing compiled binaries"`
	FQBN           string `json:"fqbn" jsonschema:"Target board FQBN (vendor:arch:board[:options])"`
	Port           string `json:"port" jsonschema:"Target serial port (e.g., COM5 or /dev/ttyUSB0)"`
	Verify         bool   `json:"verify,omitempty" jsonschema:"Verify uploaded firmware after flashing"`
	ResumeMonitor  *bool  `json:"resume_monitor,omitempty" jsonschema:"Resume serial monitor after upload if previously active (default true)"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional upload timeout in seconds (max 300)"`
}

// UploadOutput summarizes firmware upload and serial monitor release/resume outcome.
type UploadOutput struct {
	Success           bool             `json:"success"`
	FQBN              string           `json:"fqbn"`
	Port              string           `json:"port"`
	UpdatedUploadPort string           `json:"updated_upload_port,omitempty"`
	Stdout            string           `json:"stdout,omitempty"`
	Stderr            string           `json:"stderr,omitempty"`
	DurationMS        int64            `json:"duration_ms"`
	WasMonitoring     bool             `json:"was_monitoring"`
	Resumed           bool             `json:"resumed"`
	ResumedPort       string           `json:"resumed_port,omitempty"`
	FinalPortState    domain.PortState `json:"final_port_state"`
	ResumeWarning     string           `json:"resume_warning,omitempty"`
}

// SketchUpload flashes firmware while coordinating exclusive serial port ownership
// via PortCoordinator.WithUploadLock.
func (s *DoctorService) SketchUpload(ctx context.Context, in UploadInput) (*UploadOutput, error) {
	if err := fsguard.ValidateFQBN(in.FQBN); err != nil {
		return nil, err
	}
	if err := fsguard.ValidatePort(in.Port); err != nil {
		return nil, err
	}
	timeout, err := validateTimeout(in.TimeoutSeconds, maxUploadTimeoutSeconds, "upload")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.SketchPath) == "" && strings.TrimSpace(in.InputDir) == "" {
		return nil, domain.NewError(
			domain.ErrValidation,
			"sketch_upload requires either sketch_path or input_dir",
			"Provide sketch_path or a compiled input_dir inside the workspace.",
		)
	}

	var sketchAbs, inputAbs string
	if strings.TrimSpace(in.SketchPath) != "" {
		sketchAbs, err = s.workspace.Resolve(in.SketchPath, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
			AllowRoot: true,
		})
		if err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(in.InputDir) != "" {
		inputAbs, err = s.workspace.Resolve(in.InputDir, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
		})
		if err != nil {
			return nil, err
		}
	} else if sketchAbs != "" {
		if defBuild, defErr := fsguard.DefaultBuildPath(s.workspace, sketchAbs); defErr == nil {
			if fi, statErr := os.Stat(defBuild); statErr == nil && fi.IsDir() {
				inputAbs = defBuild
			}
		}
	}

	resume := true
	if in.ResumeMonitor != nil {
		resume = *in.ResumeMonitor
	}

	var uploadRes *arduino.UploadResult
	lockRes, err := s.serial.WithUploadLock(ctx, serialmon.UploadLockRequest{
		Port:          in.Port,
		ResumeMonitor: resume,
	}, func(uploadCtx context.Context) (serialmon.UploadOutcome, error) {
		res, upErr := s.cli.Upload(uploadCtx, arduino.UploadRequest{
			SketchDir: sketchAbs,
			FQBN:      in.FQBN,
			Port:      in.Port,
			InputDir:  inputAbs,
			Verify:    in.Verify,
			Timeout:   timeout,
		})
		if upErr != nil {
			return serialmon.UploadOutcome{}, upErr
		}
		uploadRes = res
		return serialmon.UploadOutcome{UpdatedUploadPort: res.UpdatedUploadPort}, nil
	})
	if err != nil {
		return nil, err
	}

	out := &UploadOutput{
		Success:           uploadRes != nil && uploadRes.Success,
		FQBN:              in.FQBN,
		Port:              in.Port,
		UpdatedUploadPort: lockRes.Outcome.UpdatedUploadPort,
		WasMonitoring:     lockRes.WasMonitoring,
		Resumed:           lockRes.Resumed,
		ResumedPort:       lockRes.ResumedPort,
		FinalPortState:    lockRes.FinalState,
		ResumeWarning:     lockRes.ResumeWarning,
	}
	if uploadRes != nil {
		out.Stdout = uploadRes.Stdout
		out.Stderr = uploadRes.Stderr
		out.DurationMS = uploadRes.Duration.Milliseconds()
	}
	return out, nil
}

// SerialStartInput configures serial_monitor_start.
type SerialStartInput struct {
	Port     string `json:"port" jsonschema:"Serial port name (e.g., COM5 or /dev/ttyUSB0)"`
	BaudRate int    `json:"baud_rate,omitempty" jsonschema:"Baud rate (default 115200)"`
	DataBits int    `json:"data_bits,omitempty" jsonschema:"Data bits (default 8)"`
}

// SerialStopInput configures serial_monitor_stop.
type SerialStopInput struct {
	Port string `json:"port" jsonschema:"Serial port name to stop monitoring"`
}

// SerialStatusOutput wraps PortStatus for MCP serialization.
type SerialStatusOutput struct {
	serialmon.PortStatus
}

// SerialMonitorStart starts exclusive serial monitoring on a port.
func (s *DoctorService) SerialMonitorStart(ctx context.Context, in SerialStartInput) (*SerialStatusOutput, error) {
	if err := fsguard.ValidatePort(in.Port); err != nil {
		return nil, err
	}
	baud := in.BaudRate
	if baud == 0 {
		baud = serialmon.DefaultBaudRate
	}
	st, err := s.serial.StartMonitor(ctx, serialmon.StartRequest{
		Port:     in.Port,
		BaudRate: baud,
		DataBits: in.DataBits,
	})
	if err != nil {
		return nil, err
	}
	return &SerialStatusOutput{PortStatus: st}, nil
}

// SerialReadInput configures serial_monitor_read.
type SerialReadInput struct {
	Port  string `json:"port" jsonschema:"Serial port name to read buffered entries from"`
	Since uint64 `json:"since,omitempty" jsonschema:"Return entries with sequence number greater than this cursor"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of entries to return (default 200, max 4096)"`
}

// SerialReadOutput wraps buffered serial entries and cursor metadata.
type SerialReadOutput struct {
	Port string `json:"port"`
	serialmon.ReadResult
}

// SerialMonitorRead reads buffered serial output entries with cursor metadata.
func (s *DoctorService) SerialMonitorRead(_ context.Context, in SerialReadInput) (*SerialReadOutput, error) {
	if err := fsguard.ValidatePort(in.Port); err != nil {
		return nil, err
	}
	if in.Limit < 0 {
		return nil, domain.NewError(
			domain.ErrValidation,
			"limit must not be negative",
			"Provide a limit between 1 and 4096, or omit it for the default (200).",
		)
	}
	limit := in.Limit
	if limit == 0 {
		limit = defaultSerialReadLimit
	} else if limit > maxSerialReadLimit {
		limit = maxSerialReadLimit
	}
	res, err := s.serial.ReadMonitor(serialmon.ReadRequest{
		Port:  in.Port,
		Since: in.Since,
		Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	return &SerialReadOutput{Port: in.Port, ReadResult: res}, nil
}

// SerialMonitorStop idempotently stops monitoring on a port.
func (s *DoctorService) SerialMonitorStop(ctx context.Context, in SerialStopInput) (*SerialStatusOutput, error) {
	if err := fsguard.ValidatePort(in.Port); err != nil {
		return nil, err
	}
	st, err := s.serial.StopMonitor(ctx, in.Port)
	if err != nil {
		return nil, err
	}
	return &SerialStatusOutput{PortStatus: st}, nil
}

// SerialDiagnoseInput configures serial_diagnose.
type SerialDiagnoseInput struct {
	Port string `json:"port" jsonschema:"Serial port name to diagnose"`
}

// SerialDiagnose runs boot-loop, wrong-baud, silence, and crash-marker heuristics.
func (s *DoctorService) SerialDiagnose(_ context.Context, in SerialDiagnoseInput) (*serialmon.DiagnoseReport, error) {
	if err := fsguard.ValidatePort(in.Port); err != nil {
		return nil, err
	}
	rep := s.serial.Diagnose(in.Port)
	return &rep, nil
}

// CrashDecodeInput configures crash_decode.
type CrashDecodeInput struct {
	SketchPath     string `json:"sketch_path" jsonschema:"Workspace-confined path to the sketch directory"`
	CrashLog       string `json:"crash_log,omitempty" jsonschema:"Raw ESP32/ESP8266 crash log; if omitted, reads from port's serial buffer"`
	Port           string `json:"port,omitempty" jsonschema:"Serial port whose buffered logs to decode when crash_log is omitted"`
	BuildPath      string `json:"build_path,omitempty" jsonschema:"Optional build directory (workspace or extra read-only build root)"`
	ELFPath        string `json:"elf_path,omitempty" jsonschema:"Optional explicit .elf file path"`
	FQBN           string `json:"fqbn,omitempty" jsonschema:"Optional board FQBN hint"`
	ChipHint       string `json:"chip_hint,omitempty" jsonschema:"Optional chip hint (e.g., esp32s3, esp32c3)"`
	AllowStaleELF  bool   `json:"allow_stale_elf,omitempty" jsonschema:"Override stale-ELF guard and decode with a warning"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional addr2line timeout in seconds (max 60)"`
}

// CrashDecodeOutput wraps the crash decoder output with the log source used.
type CrashDecodeOutput struct {
	Source string `json:"source"`
	*crash.DecodeResult
}

// CrashDecode parses and symbolicates an ESP32/ESP8266 crash dump from raw text or a monitored port buffer.
func (s *DoctorService) CrashDecode(ctx context.Context, in CrashDecodeInput) (*CrashDecodeOutput, error) {
	if strings.TrimSpace(in.SketchPath) == "" {
		return nil, domain.NewError(
			domain.ErrValidation,
			"sketch_path is required for crash_decode",
			"Provide the workspace-confined sketch directory path.",
		)
	}
	sketchAbs, err := s.workspace.Resolve(in.SketchPath, fsguard.ResolveOpts{
		MustExist: true,
		MustBeDir: true,
		AllowRoot: true,
	})
	if err != nil {
		return nil, err
	}
	if in.FQBN != "" {
		if err := fsguard.ValidateFQBN(in.FQBN); err != nil {
			return nil, err
		}
	}
	if in.Port != "" {
		if err := fsguard.ValidatePort(in.Port); err != nil {
			return nil, err
		}
	}
	if len(in.ChipHint) > maxChipHintLength {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("chip_hint exceeds maximum length of %d characters", maxChipHintLength),
			"Provide a short chip identifier such as esp32s3, esp32c3, or esp8266.",
		)
	}
	timeout, err := validateTimeout(in.TimeoutSeconds, maxCrashTimeoutSeconds, "crash_decode")
	if err != nil {
		return nil, err
	}

	source := "raw"
	crashLog := in.CrashLog
	if strings.TrimSpace(crashLog) == "" {
		if strings.TrimSpace(in.Port) == "" {
			return nil, domain.NewError(
				domain.ErrValidation,
				"crash_decode requires either crash_log or port",
				"Pass raw crash_log text or specify an active monitored port.",
			)
		}
		readRes, readErr := s.serial.ReadLatest(in.Port, maxSerialReadLimit)
		if readErr != nil {
			return nil, readErr
		}
		lines := make([]string, 0, len(readRes.Entries))
		for _, entry := range readRes.Entries {
			lines = append(lines, entry.Text)
		}
		crashLog = strings.Join(lines, "\n")
		if strings.TrimSpace(crashLog) == "" {
			return nil, domain.NewError(
				domain.ErrCrashNotDetected,
				fmt.Sprintf("no buffered serial output available on %s to decode", in.Port),
				"Start monitoring the port and reproduce the crash, or provide crash_log directly.",
			)
		}
		source = "serial_buffer"
	}

	res, err := s.crash.Decode(ctx, crash.DecodeRequest{
		CrashLog:      crashLog,
		SketchDir:     sketchAbs,
		BuildPath:     in.BuildPath,
		ELFPath:       in.ELFPath,
		FQBN:          in.FQBN,
		ChipHint:      in.ChipHint,
		AllowStaleELF: in.AllowStaleELF,
		Timeout:       timeout,
	})
	if err != nil {
		return nil, err
	}
	return &CrashDecodeOutput{
		Source:       source,
		DecodeResult: res,
	}, nil
}

// MemoryReportInput configures memory_report.
type MemoryReportInput struct {
	SketchPath     string `json:"sketch_path,omitempty" jsonschema:"Workspace-confined sketch directory (required when compile=true or build_path is omitted)"`
	BuildPath      string `json:"build_path,omitempty" jsonschema:"Optional build directory containing .arduino-mcp-memory.json"`
	FQBN           string `json:"fqbn,omitempty" jsonschema:"Target board FQBN (required when compile=true)"`
	Compile        bool   `json:"compile,omitempty" jsonschema:"Recompile the sketch before reporting memory usage"`
	Clean          bool   `json:"clean,omitempty" jsonschema:"Force clean rebuild when compile=true"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional compile timeout in seconds when compile=true (max 600)"`
}

// MemoryReportOutput returns a Flash/RAM snapshot and optional compile warnings.
type MemoryReportOutput struct {
	Compiled bool                `json:"compiled"`
	Snapshot *memreport.Snapshot `json:"snapshot"`
	Warnings []string            `json:"warnings,omitempty"`
}

// MemoryReport returns cached Flash/RAM metrics or compiles and measures on demand.
func (s *DoctorService) MemoryReport(ctx context.Context, in MemoryReportInput) (*MemoryReportOutput, error) {
	if in.Compile {
		if strings.TrimSpace(in.SketchPath) == "" || strings.TrimSpace(in.FQBN) == "" {
			return nil, domain.NewError(
				domain.ErrValidation,
				"memory_report with compile=true requires both sketch_path and fqbn",
				"Provide sketch_path and fqbn, or omit compile to read cached results.",
			)
		}
		compiled, err := s.compileAndMeasure(ctx, CompileInput{
			SketchPath:     in.SketchPath,
			FQBN:           in.FQBN,
			BuildPath:      in.BuildPath,
			Clean:          in.Clean,
			TimeoutSeconds: in.TimeoutSeconds,
		})
		if err != nil {
			return nil, err
		}
		if compiled.Memory == nil {
			return nil, domain.NewError(
				domain.ErrInternal,
				"compilation succeeded but memory snapshot could not be produced",
				strings.Join(compiled.Warnings, "; "),
			)
		}
		return &MemoryReportOutput{
			Compiled: true,
			Snapshot: compiled.Memory,
			Warnings: compiled.Warnings,
		}, nil
	}

	buildPath := strings.TrimSpace(in.BuildPath)
	if buildPath == "" {
		if strings.TrimSpace(in.SketchPath) == "" {
			return nil, domain.NewError(
				domain.ErrValidation,
				"memory_report requires either build_path or sketch_path",
				"Provide build_path or sketch_path to locate .arduino-mcp-memory.json.",
			)
		}
		sketchAbs, err := s.workspace.Resolve(in.SketchPath, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
			AllowRoot: true,
		})
		if err != nil {
			return nil, err
		}
		buildPath, err = fsguard.DefaultBuildPath(s.workspace, sketchAbs)
		if err != nil {
			return nil, err
		}
	}

	snap, err := s.memory.ReadCached(buildPath)
	if err != nil {
		return nil, err
	}
	return &MemoryReportOutput{
		Compiled: false,
		Snapshot: snap,
	}, nil
}

func validateBuildPathSafety(sketchAbs, buildAbs string) error {
	c := filepath.Clean(buildAbs)
	t := filepath.Clean(sketchAbs)
	if runtime.GOOS == "windows" {
		c = strings.ToLower(c)
		t = strings.ToLower(t)
	}
	sep := string(os.PathSeparator)
	cPrefix := c
	if !strings.HasSuffix(cPrefix, sep) {
		cPrefix += sep
	}
	if c == t || strings.HasPrefix(t, cPrefix) {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("build_path %q must not equal or contain sketch directory %q", buildAbs, sketchAbs),
			"Choose a dedicated build directory separate from (and not an ancestor of) the sketch folder.",
		)
	}
	for _, seg := range strings.FieldsFunc(filepath.ToSlash(filepath.Clean(buildAbs)), func(r rune) bool { return r == '/' }) {
		if (runtime.GOOS == "windows" && strings.EqualFold(seg, ".git")) || seg == ".git" {
			return domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("build_path %q must not target a .git directory", buildAbs),
				"Choose a build directory outside .git metadata.",
			)
		}
	}
	return nil
}

func validateTimeout(seconds, maxSeconds int, op string) (time.Duration, error) {
	if seconds < 0 {
		return 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("%s timeout_seconds must not be negative", op),
			fmt.Sprintf("Provide a value between 1 and %d, or omit for the default.", maxSeconds),
		)
	}
	if seconds == 0 {
		return 0, nil
	}
	if seconds > maxSeconds {
		seconds = maxSeconds
	}
	return time.Duration(seconds) * time.Second, nil
}
