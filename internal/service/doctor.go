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
	maxCompileTimeoutSeconds     = 600
	maxUploadTimeoutSeconds      = 300
	maxCrashTimeoutSeconds       = 60
	maxCoreInstallTimeoutSeconds = 600
	maxLibInstallTimeoutSeconds  = 600
	maxLibSearchTimeoutSeconds   = 120
	defaultLibSearchLimit        = 25
	maxLibSearchLimit            = 100
	maxChipHintLength            = 64
	defaultSerialReadLimit       = 200
	maxSerialReadLimit           = 4096
	defaultMetadataCacheTTL      = 30 * time.Second
)

// Deps supplies all injected subsystems to DoctorService.
type Deps struct {
	CLI                arduino.Client
	Artifacts          artifacts.ElfArtifactResolver
	Crash              crash.Decoder
	Serial             *serialmon.PortCoordinator
	Memory             *memreport.Reporter
	Workspace          fsguard.WorkspaceResolver
	ExtraRoots         []*fsguard.ReadOnlyRootGuard
	Clock              domain.Clock
	Logger             *slog.Logger
	CLIBinary          string
	CLIDiscoverySource string
	MemConfig          memreport.Config
	MetadataCacheTTL   time.Duration
}

// DoctorService orchestrates M1-M3 and memreport operations behind a typed application facade.
type DoctorService struct {
	cli                arduino.Client
	artifacts          artifacts.ElfArtifactResolver
	crash              crash.Decoder
	serial             *serialmon.PortCoordinator
	memory             *memreport.Reporter
	workspace          fsguard.WorkspaceResolver
	extraRoots         []*fsguard.ReadOnlyRootGuard
	clock              domain.Clock
	logger             *slog.Logger
	cliBinary          string
	cliDiscoverySource string
	memConfig          memreport.Config
	metaCache          *metadataCache
	buildLocks         *buildPathLocker
	pkgLock            chan struct{}
	lastCrashMu        sync.RWMutex
	lastCrash          *CrashDecodeOutput
}

type buildLockEntry struct {
	ch   chan struct{}
	refs int
}

// buildPathLocker serializes concurrent compile/manifest/memory writes targeting
// the same canonical build_path while letting distinct build_paths run in parallel.
type buildPathLocker struct {
	mu      sync.Mutex
	entries map[string]*buildLockEntry
}

func newBuildPathLocker() *buildPathLocker {
	return &buildPathLocker{entries: make(map[string]*buildLockEntry)}
}

func canonicalBuildLockKey(buildAbs string) string {
	key := filepath.Clean(buildAbs)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}

func (l *buildPathLocker) lock(ctx context.Context, buildAbs string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, domain.WrapError(
			domain.ErrInternal,
			fmt.Sprintf("canceled while waiting for build lock on %q", buildAbs),
			"Retry compilation when the concurrent build completes.",
			err,
		)
	}
	key := canonicalBuildLockKey(buildAbs)

	l.mu.Lock()
	entry, ok := l.entries[key]
	if !ok {
		entry = &buildLockEntry{ch: make(chan struct{}, 1)}
		l.entries[key] = entry
	}
	entry.refs++
	l.mu.Unlock()

	select {
	case entry.ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-entry.ch
				l.releaseRef(key, entry)
			})
		}, nil
	case <-ctx.Done():
		l.releaseRef(key, entry)
		return nil, domain.WrapError(
			domain.ErrInternal,
			fmt.Sprintf("canceled while waiting for build lock on %q", buildAbs),
			"Retry compilation when the concurrent build completes.",
			ctx.Err(),
		)
	}
}

func (l *buildPathLocker) releaseRef(key string, entry *buildLockEntry) {
	l.mu.Lock()
	entry.refs--
	if entry.refs == 0 && l.entries[key] == entry {
		delete(l.entries, key)
	}
	l.mu.Unlock()
}

type cacheEntry[T any] struct {
	val       T
	expiresAt time.Time
	valid     bool
}

type metadataCache struct {
	mu       sync.Mutex
	ttl      time.Duration
	clock    domain.Clock
	version  cacheEntry[arduino.VersionInfo]
	config   cacheEntry[arduino.ConfigDumpResult]
	cores    cacheEntry[[]arduino.InstalledCore]
	coresGen uint64
}

func cloneCores(in []arduino.InstalledCore) []arduino.InstalledCore {
	if in == nil {
		return nil
	}
	out := make([]arduino.InstalledCore, len(in))
	copy(out, in)
	return out
}

func (c *metadataCache) getVersion(now time.Time) (*arduino.VersionInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.version.valid || !now.Before(c.version.expiresAt) {
		return nil, false
	}
	cp := c.version.val
	return &cp, true
}

func (c *metadataCache) setVersion(v *arduino.VersionInfo) {
	if v == nil || c.ttl <= 0 {
		return
	}
	c.mu.Lock()
	c.version = cacheEntry[arduino.VersionInfo]{
		val:       *v,
		expiresAt: c.clock.Now().Add(c.ttl),
		valid:     true,
	}
	c.mu.Unlock()
}

func (c *metadataCache) getConfig(now time.Time) (*arduino.ConfigDumpResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.config.valid || !now.Before(c.config.expiresAt) {
		return nil, false
	}
	cp := c.config.val
	return &cp, true
}

func (c *metadataCache) setConfig(cfg *arduino.ConfigDumpResult) {
	if cfg == nil || c.ttl <= 0 {
		return
	}
	c.mu.Lock()
	c.config = cacheEntry[arduino.ConfigDumpResult]{
		val:       *cfg,
		expiresAt: c.clock.Now().Add(c.ttl),
		valid:     true,
	}
	c.mu.Unlock()
}

func (c *metadataCache) getCores(now time.Time) ([]arduino.InstalledCore, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cores.valid || !now.Before(c.cores.expiresAt) {
		return nil, false
	}
	return cloneCores(c.cores.val), true
}

func (c *metadataCache) coresGeneration() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.coresGen
}

func (c *metadataCache) setCoresIfGen(gen uint64, cores []arduino.InstalledCore) {
	if c.ttl <= 0 {
		return
	}
	c.mu.Lock()
	if c.coresGen == gen {
		c.cores = cacheEntry[[]arduino.InstalledCore]{
			val:       cloneCores(cores),
			expiresAt: c.clock.Now().Add(c.ttl),
			valid:     true,
		}
	}
	c.mu.Unlock()
}

func (c *metadataCache) invalidateCores() {
	c.mu.Lock()
	c.coresGen++
	c.cores.valid = false
	c.mu.Unlock()
}

func (c *metadataCache) setCores(cores []arduino.InstalledCore) {
	if c.ttl <= 0 {
		return
	}
	c.mu.Lock()
	c.cores = cacheEntry[[]arduino.InstalledCore]{
		val:       cloneCores(cores),
		expiresAt: c.clock.Now().Add(c.ttl),
		valid:     true,
	}
	c.mu.Unlock()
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
	cacheTTL := deps.MetadataCacheTTL
	if cacheTTL == 0 {
		cacheTTL = defaultMetadataCacheTTL
	} else if cacheTTL < 0 {
		cacheTTL = 0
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
		metaCache: &metadataCache{
			ttl:   cacheTTL,
			clock: clk,
		},
		buildLocks: newBuildPathLocker(),
		pkgLock:    make(chan struct{}, 1),
	}, nil
}

func (s *DoctorService) acquirePkgLock(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, domain.WrapError(
			domain.ErrInternal,
			"canceled while waiting for package manager lock",
			"Retry after the concurrent package operation completes.",
			err,
		)
	}
	select {
	case s.pkgLock <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-s.pkgLock
			})
		}, nil
	case <-ctx.Done():
		return nil, domain.WrapError(
			domain.ErrInternal,
			"canceled while waiting for package manager lock",
			"Retry after the concurrent package operation completes.",
			ctx.Err(),
		)
	}
}

// CloseAll cleanly shuts down all active serial monitoring sessions.
func (s *DoctorService) CloseAll(ctx context.Context) error {
	if s == nil || s.serial == nil {
		return nil
	}
	return s.serial.CloseAll(ctx)
}

// EnvironmentCheckInput configures doctor_environment_check.
type EnvironmentCheckInput struct {
	Refresh bool `json:"refresh,omitempty" jsonschema:"Bypass cached CLI metadata and re-query arduino-cli directly"`
}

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
	WorkspaceRoots     []string                `json:"workspace_roots,omitempty"`
	WorkspaceSource    string                  `json:"workspace_source,omitempty"`
	ExtraBuildRoots    []string                `json:"extra_build_roots,omitempty"`
	ActiveSessions     int                     `json:"active_sessions"`
	InstalledCores     []arduino.InstalledCore `json:"installed_cores,omitempty"`
	ToolchainProbes    []ToolchainProbe        `json:"toolchain_probes"`
	Issues             []string                `json:"issues,omitempty"`
}

// DoctorEnvironmentCheck inspects arduino-cli, data directory, installed cores, workspace confinement,
// active serial sessions, and non-shell Arduino15/packages addr2line probes.
func (s *DoctorService) DoctorEnvironmentCheck(ctx context.Context, in EnvironmentCheckInput) (*EnvironmentCheckOutput, error) {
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

	wsRoots := s.workspace.Roots()
	wsRoot := s.workspace.Root()
	if len(wsRoots) > 0 {
		wsRoot = wsRoots[0]
	}

	out := &EnvironmentCheckOutput{
		CLIBinary:          s.cliBinary,
		CLIDiscoverySource: s.cliDiscoverySource,
		WorkspaceRoot:      wsRoot,
		WorkspaceRoots:     wsRoots,
		WorkspaceSource:    string(s.workspace.Source()),
		ExtraBuildRoots:    extraPaths,
		ActiveSessions:     activeCount,
	}

	now := s.clock.Now()
	useCache := s.metaCache != nil && s.metaCache.ttl > 0 && !in.Refresh

	var (
		ver      *arduino.VersionInfo
		verErr   error
		cfg      *arduino.ConfigDumpResult
		cfgErr   error
		cores    []arduino.InstalledCore
		coresHit bool
		coresErr error
		wg       sync.WaitGroup
	)
	if useCache {
		if cached, ok := s.metaCache.getVersion(now); ok {
			ver = cached
		}
		if cached, ok := s.metaCache.getConfig(now); ok {
			cfg = cached
		}
		if cached, ok := s.metaCache.getCores(now); ok {
			cores = cached
			coresHit = true
		}
	}
	if ver == nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ver, verErr = s.cli.Version(ctx)
			if verErr == nil && ver != nil && s.metaCache != nil && s.metaCache.ttl > 0 {
				s.metaCache.setVersion(ver)
			}
		}()
	}
	if cfg == nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg, cfgErr = s.cli.ConfigDump(ctx)
			if cfgErr == nil && cfg != nil && s.metaCache != nil && s.metaCache.ttl > 0 {
				s.metaCache.setConfig(cfg)
			}
		}()
	}
	if !coresHit {
		var coresGen uint64
		if s.metaCache != nil {
			coresGen = s.metaCache.coresGeneration()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cores, coresErr = s.cli.CoreList(ctx)
			if coresErr == nil && s.metaCache != nil && s.metaCache.ttl > 0 {
				s.metaCache.setCoresIfGen(coresGen, cores)
			}
		}()
	}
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
		out.InstalledCores = cloneCores(cores)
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
	probeResults := tcResolver.ProbeArches(ctx, out.DataDir, probedArches)
	out.ToolchainProbes = make([]ToolchainProbe, 0, len(probeResults))
	for _, res := range probeResults {
		out.ToolchainProbes = append(out.ToolchainProbes, classifyToolchainProbe(res.Arch, res.Resolution, res.Err))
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

// BoardListAllInput configures board_listall.
type BoardListAllInput struct {
	Query      string `json:"query,omitempty" jsonschema:"Optional filter query to match board names or FQBNs"`
	ShowHidden bool   `json:"show_hidden,omitempty" jsonschema:"Include hidden boards from installed platforms"`
}

// BoardListAllOutput returns compact board definitions from installed cores.
type BoardListAllOutput struct {
	Boards []arduino.BoardSummary `json:"boards"`
}

// BoardListAll lists boards provided by installed platforms.
func (s *DoctorService) BoardListAll(ctx context.Context, in BoardListAllInput) (*BoardListAllOutput, error) {
	boards, err := s.cli.BoardListAll(ctx, arduino.BoardListAllRequest{
		Query:      in.Query,
		ShowHidden: in.ShowHidden,
	})
	if err != nil {
		return nil, err
	}
	if boards == nil {
		boards = []arduino.BoardSummary{}
	}
	return &BoardListAllOutput{Boards: boards}, nil
}

// BoardDetailsInput configures board_details.
type BoardDetailsInput struct {
	FQBN string `json:"fqbn" jsonschema:"Target board FQBN (vendor:arch:board[:options])"`
}

// BoardDetailsOutput returns compact board metadata and menu options.
type BoardDetailsOutput struct {
	*arduino.BoardDetails
}

// BoardDetails queries configuration options and programmers for a board FQBN.
func (s *DoctorService) BoardDetails(ctx context.Context, in BoardDetailsInput) (*BoardDetailsOutput, error) {
	if err := fsguard.ValidateFQBN(in.FQBN); err != nil {
		return nil, err
	}
	det, err := s.cli.BoardDetails(ctx, in.FQBN)
	if err != nil {
		return nil, err
	}
	return &BoardDetailsOutput{BoardDetails: det}, nil
}

// CoreListInput configures core_list.
type CoreListInput struct {
	Refresh bool `json:"refresh,omitempty" jsonschema:"Bypass cached core list metadata and re-query arduino-cli directly"`
}

// CoreListOutput returns installed Arduino board platforms.
type CoreListOutput struct {
	Cores []arduino.InstalledCore `json:"cores"`
}

// CoreList lists installed board platforms using the shared generation-stamped metadata cache.
func (s *DoctorService) CoreList(ctx context.Context, in CoreListInput) (*CoreListOutput, error) {
	useCache := s.metaCache != nil && s.metaCache.ttl > 0 && !in.Refresh
	if useCache {
		if cached, ok := s.metaCache.getCores(s.clock.Now()); ok {
			if cached == nil {
				cached = []arduino.InstalledCore{}
			}
			return &CoreListOutput{Cores: cached}, nil
		}
	}
	var gen uint64
	if s.metaCache != nil {
		gen = s.metaCache.coresGeneration()
	}
	cores, err := s.cli.CoreList(ctx)
	if err != nil {
		return nil, err
	}
	if s.metaCache != nil && s.metaCache.ttl > 0 {
		s.metaCache.setCoresIfGen(gen, cores)
	}
	if cores == nil {
		cores = []arduino.InstalledCore{}
	}
	return &CoreListOutput{Cores: cloneCores(cores)}, nil
}

// CoreInstallInput configures core_install.
type CoreInstallInput struct {
	CoreSpec       string `json:"core_spec" jsonschema:"Board core identifier formatted as packager:arch or packager:arch@version"`
	UpdateIndex    bool   `json:"update_index,omitempty" jsonschema:"Run core update-index before installing"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional timeout in seconds (max 600)"`
}

// CoreInstallOutput summarizes a core installation result.
type CoreInstallOutput struct {
	CoreSpec     string `json:"core_spec"`
	UpdatedIndex bool   `json:"updated_index"`
	Output       string `json:"output,omitempty"`
	Stderr       string `json:"stderr,omitempty"`
	DurationMS   int64  `json:"duration_ms"`
}

// CoreInstall validates inputs, serializes via pkgLock, installs the core, and always
// invalidates the generation-stamped cores cache before releasing pkgLock.
func (s *DoctorService) CoreInstall(ctx context.Context, in CoreInstallInput) (*CoreInstallOutput, error) {
	if err := fsguard.ValidateCoreSpec(in.CoreSpec); err != nil {
		return nil, err
	}
	timeout, err := validateTimeout(in.TimeoutSeconds, maxCoreInstallTimeoutSeconds, "core_install")
	if err != nil {
		return nil, err
	}
	unlock, err := s.acquirePkgLock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if s.metaCache != nil {
		defer s.metaCache.invalidateCores()
	}
	res, err := s.cli.CoreInstall(ctx, arduino.CoreInstallRequest{
		CoreSpec:    in.CoreSpec,
		UpdateIndex: in.UpdateIndex,
		Timeout:     timeout,
	})
	if err != nil {
		return nil, err
	}
	return &CoreInstallOutput{
		CoreSpec:     res.CoreSpec,
		UpdatedIndex: res.UpdatedIndex,
		Output:       res.Output,
		Stderr:       res.Stderr,
		DurationMS:   res.Duration.Milliseconds(),
	}, nil
}

// LibListInput configures lib_list.
type LibListInput struct {
	All       bool   `json:"all,omitempty" jsonschema:"Include built-in and platform-bundled libraries"`
	Updatable bool   `json:"updatable,omitempty" jsonschema:"Show only libraries with newer versions available"`
	FQBN      string `json:"fqbn,omitempty" jsonschema:"Optional target board FQBN to scope platform libraries"`
}

// LibListOutput returns installed Arduino libraries.
type LibListOutput struct {
	Libraries []arduino.InstalledLibrary `json:"libraries"`
}

// LibList lists installed Arduino libraries.
func (s *DoctorService) LibList(ctx context.Context, in LibListInput) (*LibListOutput, error) {
	if in.FQBN != "" {
		if err := fsguard.ValidateFQBN(in.FQBN); err != nil {
			return nil, err
		}
	}
	libs, err := s.cli.LibList(ctx, arduino.LibListRequest{
		All:       in.All,
		Updatable: in.Updatable,
		FQBN:      in.FQBN,
	})
	if err != nil {
		return nil, err
	}
	if libs == nil {
		libs = []arduino.InstalledLibrary{}
	}
	return &LibListOutput{Libraries: libs}, nil
}

// LibSearchInput configures lib_search.
type LibSearchInput struct {
	Query          string `json:"query" jsonschema:"Search query (2..128 chars; whitespace-separated AND terms)"`
	Limit          int    `json:"limit,omitempty" jsonschema:"Maximum number of results to return (default 25, max 100)"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional timeout in seconds (max 120)"`
}

// LibSearchOutput returns bounded library index search hits as a JSON object.
type LibSearchOutput struct {
	Query        string                     `json:"query"`
	TotalMatches int                        `json:"total_matches"`
	Returned     int                        `json:"returned"`
	Truncated    bool                       `json:"truncated"`
	Libraries    []arduino.LibrarySearchHit `json:"libraries"`
}

// LibSearch searches the Arduino Library Index with strict query, limit, and timeout validation.
func (s *DoctorService) LibSearch(ctx context.Context, in LibSearchInput) (*LibSearchOutput, error) {
	timeout, err := validateTimeout(in.TimeoutSeconds, maxLibSearchTimeoutSeconds, "lib_search")
	if err != nil {
		return nil, err
	}
	if err := fsguard.ValidateSearchQuery(in.Query); err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit == 0 {
		limit = defaultLibSearchLimit
	} else if limit < 0 || limit > maxLibSearchLimit {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("lib_search limit must be between 1 and %d (got %d)", maxLibSearchLimit, limit),
			"Provide a limit between 1 and 100, or omit for the default (25).",
		)
	}
	res, err := s.cli.LibSearch(ctx, arduino.LibSearchRequest{
		Query:   in.Query,
		Limit:   limit,
		Timeout: timeout,
	})
	if err != nil {
		return nil, err
	}
	libs := res.Libraries
	if libs == nil {
		libs = []arduino.LibrarySearchHit{}
	}
	return &LibSearchOutput{
		Query:        res.Query,
		TotalMatches: res.TotalMatches,
		Returned:     res.Returned,
		Truncated:    res.Truncated,
		Libraries:    libs,
	}, nil
}

// LibInstallInput configures lib_install.
type LibInstallInput struct {
	LibrarySpec    string `json:"library_spec" jsonschema:"Arduino Library Index name optionally pinned with @version"`
	UpdateIndex    bool   `json:"update_index,omitempty" jsonschema:"Run lib update-index before installing"`
	NoDeps         bool   `json:"no_deps,omitempty" jsonschema:"Skip installing library dependencies (--no-deps)"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional timeout in seconds (max 600)"`
}

// LibInstallOutput summarizes a library installation result.
type LibInstallOutput struct {
	LibrarySpec  string `json:"library_spec"`
	UpdatedIndex bool   `json:"updated_index"`
	NoDeps       bool   `json:"no_deps"`
	Output       string `json:"output,omitempty"`
	Stderr       string `json:"stderr,omitempty"`
	DurationMS   int64  `json:"duration_ms"`
}

// LibInstall validates inputs, serializes via pkgLock, and installs a library from the official index.
func (s *DoctorService) LibInstall(ctx context.Context, in LibInstallInput) (*LibInstallOutput, error) {
	if err := fsguard.ValidateLibrarySpec(in.LibrarySpec); err != nil {
		return nil, err
	}
	timeout, err := validateTimeout(in.TimeoutSeconds, maxLibInstallTimeoutSeconds, "lib_install")
	if err != nil {
		return nil, err
	}
	unlock, err := s.acquirePkgLock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	res, err := s.cli.LibInstall(ctx, arduino.LibInstallRequest{
		LibrarySpec: in.LibrarySpec,
		UpdateIndex: in.UpdateIndex,
		NoDeps:      in.NoDeps,
		Timeout:     timeout,
	})
	if err != nil {
		return nil, err
	}
	return &LibInstallOutput{
		LibrarySpec:  res.LibrarySpec,
		UpdatedIndex: res.UpdatedIndex,
		NoDeps:       res.NoDeps,
		Output:       res.Output,
		Stderr:       res.Stderr,
		DurationMS:   res.Duration.Milliseconds(),
	}, nil
}

// CompileInput configures sketch_compile.
type CompileInput struct {
	SketchPath     string `json:"sketch_path" jsonschema:"Workspace-confined path to the Arduino sketch directory"`
	FQBN           string `json:"fqbn,omitempty" jsonschema:"Optional target board FQBN; inferred from sketch.yaml, build manifest, or unique connected board when omitted"`
	BuildPath      string `json:"build_path,omitempty" jsonschema:"Optional workspace-confined build output directory"`
	ExportBinaries bool   `json:"export_binaries,omitempty" jsonschema:"Export compiled binaries alongside the sketch"`
	Warnings       string `json:"warnings,omitempty" jsonschema:"Compiler warnings level: none, default, more, or all"`
	Clean          bool   `json:"clean,omitempty" jsonschema:"Force clean rebuild before compiling"`
	Verbose        bool   `json:"verbose,omitempty" jsonschema:"Include full compiler stdout and per-file manifest source hashes in the response"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional compile timeout in seconds (max 600)"`
}

// CompileManifestSummary exposes build manifest metadata in sketch_compile responses,
// omitting per-file source digests by default for token efficiency while keeping
// the full manifest persisted on disk.
type CompileManifestSummary struct {
	SchemaVersion int                          `json:"schema_version"`
	SketchRelPath string                       `json:"sketch_rel_path"`
	FQBN          string                       `json:"fqbn"`
	ELFRelPath    string                       `json:"elf_rel_path"`
	ELFSHA256     string                       `json:"elf_sha256"`
	ELFSizeBytes  int64                        `json:"elf_size_bytes"`
	CompilerPath  string                       `json:"compiler_path,omitempty"`
	BuiltAtUTC    time.Time                    `json:"built_at_utc"`
	SourceCount   int                          `json:"source_count"`
	Sources       []artifacts.SourceFileDigest `json:"sources,omitempty"`
}

func summarizeManifest(m *artifacts.BuildManifest, includeSources bool) *CompileManifestSummary {
	if m == nil {
		return nil
	}
	summary := &CompileManifestSummary{
		SchemaVersion: m.SchemaVersion,
		SketchRelPath: m.SketchRelPath,
		FQBN:          m.FQBN,
		ELFRelPath:    m.ELFRelPath,
		ELFSHA256:     m.ELFSHA256,
		ELFSizeBytes:  m.ELFSizeBytes,
		CompilerPath:  m.CompilerPath,
		BuiltAtUTC:    m.BuiltAtUTC,
		SourceCount:   len(m.Sources),
	}
	if includeSources && len(m.Sources) > 0 {
		summary.Sources = make([]artifacts.SourceFileDigest, len(m.Sources))
		copy(summary.Sources, m.Sources)
	}
	return summary
}

// CompileOutput summarizes compilation, manifest recording, and Flash/RAM memory usage.
type CompileOutput struct {
	Success      bool                    `json:"success"`
	FQBN         string                  `json:"fqbn"`
	SketchPath   string                  `json:"sketch_path"`
	BuildPath    string                  `json:"build_path"`
	CompilerOut  string                  `json:"compiler_out,omitempty"`
	CompilerErr  string                  `json:"compiler_err,omitempty"`
	CompilerPath string                  `json:"compiler_path,omitempty"`
	DurationMS   int64                   `json:"duration_ms"`
	Manifest     *CompileManifestSummary `json:"manifest,omitempty"`
	Memory       *memreport.Snapshot     `json:"memory,omitempty"`
	Warnings     []string                `json:"warnings,omitempty"`
}

// SketchCompile validates inputs, compiles a sketch, records the build manifest,
// and computes/persists the Flash/RAM memory snapshot.
func (s *DoctorService) SketchCompile(ctx context.Context, in CompileInput) (*CompileOutput, error) {
	return s.compileAndMeasure(ctx, in)
}

func (s *DoctorService) compileAndMeasure(ctx context.Context, in CompileInput) (*CompileOutput, error) {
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

	fqbn, err := s.resolveFQBN(ctx, in.FQBN, sketchAbs, buildAbs, "")
	if err != nil {
		return nil, err
	}

	unlock, err := s.buildLocks.lock(ctx, buildAbs)
	if err != nil {
		return nil, err
	}
	defer unlock()

	res, err := s.cli.Compile(ctx, arduino.CompileRequest{
		SketchDir:      sketchAbs,
		FQBN:           fqbn,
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
		FQBN:         fqbn,
		SketchPath:   res.SketchDir,
		BuildPath:    res.BuildPath,
		CompilerErr:  res.CompilerErr,
		CompilerPath: res.CompilerPath,
		DurationMS:   res.Duration.Milliseconds(),
	}
	if res.FQBN != "" {
		out.FQBN = res.FQBN
	}
	if !res.Success {
		out.CompilerOut = res.CompilerOut
		return out, nil
	}
	if in.Verbose {
		out.CompilerOut = res.CompilerOut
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
		out.Manifest = summarizeManifest(manifest, in.Verbose)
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
	FQBN           string `json:"fqbn,omitempty" jsonschema:"Optional target board FQBN; inferred from sketch.yaml, build manifest, or unique connected board when omitted"`
	Port           string `json:"port,omitempty" jsonschema:"Optional target serial port; inferred from unique active monitor session or unique detected board when omitted"`
	CompileFirst   bool   `json:"compile_first,omitempty" jsonschema:"Compile the sketch before uploading (requires sketch_path)"`
	WaitBootMS     int    `json:"wait_boot_ms,omitempty" jsonschema:"Optional milliseconds (0-5000) to collect post-upload boot logs when serial monitoring resumes"`
	Verify         bool   `json:"verify,omitempty" jsonschema:"Verify uploaded firmware after flashing"`
	ResumeMonitor  *bool  `json:"resume_monitor,omitempty" jsonschema:"Resume serial monitor after upload if previously active (default true)"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional upload timeout in seconds (max 300)"`
}

// UploadOutput summarizes firmware upload and serial monitor release/resume outcome.
type UploadOutput struct {
	Success           bool                 `json:"success"`
	FQBN              string               `json:"fqbn"`
	Port              string               `json:"port"`
	UpdatedUploadPort string               `json:"updated_upload_port,omitempty"`
	Stdout            string               `json:"stdout,omitempty"`
	Stderr            string               `json:"stderr,omitempty"`
	DurationMS        int64                `json:"duration_ms"`
	WasMonitoring     bool                 `json:"was_monitoring"`
	Resumed           bool                 `json:"resumed"`
	ResumedPort       string               `json:"resumed_port,omitempty"`
	FinalPortState    domain.PortState     `json:"final_port_state"`
	ResumeWarning     string               `json:"resume_warning,omitempty"`
	Compile           *CompileOutput       `json:"compile,omitempty"`
	BootLogs          []serialmon.LogEntry `json:"boot_logs,omitempty"`
}

// SketchUpload flashes firmware while coordinating exclusive serial port ownership
// via PortCoordinator.WithUploadLock.
func (s *DoctorService) SketchUpload(ctx context.Context, in UploadInput) (*UploadOutput, error) {
	timeout, err := validateTimeout(in.TimeoutSeconds, maxUploadTimeoutSeconds, "upload")
	if err != nil {
		return nil, err
	}
	if in.WaitBootMS < 0 || in.WaitBootMS > serialmon.MaxWaitMS {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("wait_boot_ms must be between 0 and %d", serialmon.MaxWaitMS),
			fmt.Sprintf("Provide a wait_boot_ms value between 0 and %d milliseconds.", serialmon.MaxWaitMS),
		)
	}
	if in.CompileFirst {
		if strings.TrimSpace(in.SketchPath) == "" {
			return nil, domain.NewError(
				domain.ErrValidation,
				"sketch_upload with compile_first=true requires sketch_path",
				"Provide the workspace-confined sketch_path to compile before uploading.",
			)
		}
	} else if strings.TrimSpace(in.SketchPath) == "" && strings.TrimSpace(in.InputDir) == "" {
		return nil, domain.NewError(
			domain.ErrValidation,
			"sketch_upload requires either sketch_path or input_dir",
			"Provide sketch_path or a compiled input_dir inside the workspace.",
		)
	}

	var sketchAbs, inputAbs, manifestBuildDir string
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
	if in.CompileFirst {
		if strings.TrimSpace(in.InputDir) != "" {
			manifestBuildDir, err = s.workspace.Resolve(in.InputDir, fsguard.ResolveOpts{})
			if err != nil {
				return nil, err
			}
		} else if sketchAbs != "" {
			if defBuild, defErr := fsguard.DefaultBuildPath(s.workspace, sketchAbs); defErr == nil {
				manifestBuildDir = defBuild
			}
		}
	} else {
		if strings.TrimSpace(in.InputDir) != "" {
			inputAbs, err = s.workspace.Resolve(in.InputDir, fsguard.ResolveOpts{
				MustExist: true,
				MustBeDir: true,
			})
			if err != nil {
				return nil, err
			}
			manifestBuildDir = inputAbs
		} else if sketchAbs != "" {
			if defBuild, defErr := fsguard.DefaultBuildPath(s.workspace, sketchAbs); defErr == nil {
				manifestBuildDir = defBuild
				if fi, statErr := os.Stat(defBuild); statErr == nil && fi.IsDir() {
					inputAbs = defBuild
				}
			}
		}
	}

	var blCache boardListCache
	port, err := s.resolvePortWithCache(ctx, in.Port, &blCache)
	if err != nil {
		return nil, err
	}
	fqbn, err := s.resolveFQBNWithCache(ctx, in.FQBN, sketchAbs, manifestBuildDir, port, &blCache)
	if err != nil {
		return nil, err
	}

	var compileOut *CompileOutput
	if in.CompileFirst {
		compileOut, err = s.compileAndMeasure(ctx, CompileInput{
			SketchPath: sketchAbs,
			FQBN:       fqbn,
			BuildPath:  in.InputDir,
		})
		if err != nil {
			return nil, err
		}
		if !compileOut.Success {
			return nil, domain.NewError(
				domain.ErrCompileFailed,
				"compilation failed before upload; aborting upload",
				"Inspect compile diagnostics in details and fix errors before retrying.",
			).WithDetails(map[string]any{"compile": compileOut})
		}
		inputAbs = compileOut.BuildPath
		if compileOut.FQBN != "" {
			fqbn = compileOut.FQBN
		}
	}

	resume := true
	if in.ResumeMonitor != nil {
		resume = *in.ResumeMonitor
	}

	var (
		uploadRes       *arduino.UploadResult
		preUploadCursor uint64
	)
	lockRes, err := s.serial.WithUploadLock(ctx, serialmon.UploadLockRequest{
		Port:          port,
		ResumeMonitor: resume,
	}, func(uploadCtx context.Context) (serialmon.UploadOutcome, error) {
		if in.WaitBootMS > 0 {
			preUploadCursor = s.serial.Status(port).Buffer.LastSeq
		}
		res, upErr := s.cli.Upload(uploadCtx, arduino.UploadRequest{
			SketchDir: sketchAbs,
			FQBN:      fqbn,
			Port:      port,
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
		FQBN:              fqbn,
		Port:              port,
		UpdatedUploadPort: lockRes.Outcome.UpdatedUploadPort,
		WasMonitoring:     lockRes.WasMonitoring,
		Resumed:           lockRes.Resumed,
		ResumedPort:       lockRes.ResumedPort,
		FinalPortState:    lockRes.FinalState,
		ResumeWarning:     lockRes.ResumeWarning,
		Compile:           compileOut,
	}
	if uploadRes != nil {
		out.Stdout = uploadRes.Stdout
		out.Stderr = uploadRes.Stderr
		out.DurationMS = uploadRes.Duration.Milliseconds()
	}

	if in.WaitBootMS > 0 && lockRes.Resumed && lockRes.ResumedPort != "" {
		bootRes, bootErr := s.serial.ReadMonitor(ctx, serialmon.ReadRequest{
			Port:   lockRes.ResumedPort,
			Since:  preUploadCursor,
			Limit:  defaultSerialReadLimit,
			WaitMS: in.WaitBootMS,
		})
		if bootErr != nil {
			warn := fmt.Sprintf("post-upload boot log read failed: %v", bootErr)
			if out.ResumeWarning != "" {
				out.ResumeWarning += "; " + warn
			} else {
				out.ResumeWarning = warn
			}
		} else {
			out.BootLogs = bootRes.Entries
		}
	}
	return out, nil
}

// SerialStartInput configures serial_monitor_start.
type SerialStartInput struct {
	Port     string `json:"port,omitempty" jsonschema:"Optional serial port name; inferred from unique active session or unique detected board when omitted"`
	BaudRate int    `json:"baud_rate,omitempty" jsonschema:"Baud rate (default 115200)"`
	DataBits int    `json:"data_bits,omitempty" jsonschema:"Data bits (default 8)"`
}

// SerialStopInput configures serial_monitor_stop.
type SerialStopInput struct {
	Port string `json:"port,omitempty" jsonschema:"Optional serial port name to stop monitoring; inferred when omitted"`
}

// SerialStatusOutput wraps PortStatus for MCP serialization.
type SerialStatusOutput struct {
	serialmon.PortStatus
}

// SerialMonitorStart starts exclusive serial monitoring on a port.
func (s *DoctorService) SerialMonitorStart(ctx context.Context, in SerialStartInput) (*SerialStatusOutput, error) {
	port, err := s.resolvePort(ctx, in.Port)
	if err != nil {
		return nil, err
	}
	baud := in.BaudRate
	if baud == 0 {
		baud = serialmon.DefaultBaudRate
	}
	st, err := s.serial.StartMonitor(ctx, serialmon.StartRequest{
		Port:     port,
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
	Port         string `json:"port,omitempty" jsonschema:"Optional serial port name to read buffered entries from; inferred when omitted"`
	Since        uint64 `json:"since,omitempty" jsonschema:"Return entries with sequence number greater than this cursor"`
	Limit        int    `json:"limit,omitempty" jsonschema:"Maximum number of entries to return (default 200, max 4096)"`
	WaitMS       int    `json:"wait_ms,omitempty" jsonschema:"Optional long-poll timeout in milliseconds (0-5000)"`
	UntilPattern string `json:"until_pattern,omitempty" jsonschema:"Optional RE2 regex to wait for when wait_ms > 0 (max 256 bytes)"`
}

// SerialReadOutput wraps buffered serial entries and cursor metadata.
type SerialReadOutput struct {
	Port string `json:"port"`
	serialmon.ReadResult
}

// SerialMonitorRead reads buffered serial output entries with cursor metadata.
func (s *DoctorService) SerialMonitorRead(ctx context.Context, in SerialReadInput) (*SerialReadOutput, error) {
	port, err := s.resolvePort(ctx, in.Port)
	if err != nil {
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
	res, err := s.serial.ReadMonitor(ctx, serialmon.ReadRequest{
		Port:         port,
		Since:        in.Since,
		Limit:        limit,
		WaitMS:       in.WaitMS,
		UntilPattern: in.UntilPattern,
	})
	if err != nil {
		return nil, err
	}
	return &SerialReadOutput{Port: port, ReadResult: res}, nil
}

// SerialWriteInput configures serial_monitor_write.
type SerialWriteInput struct {
	Port       string `json:"port,omitempty" jsonschema:"Optional serial port name to write to; inferred when omitted"`
	Data       string `json:"data" jsonschema:"Text payload to send to the active serial monitor"`
	LineEnding string `json:"line_ending,omitempty" jsonschema:"Line ending to append: lf (default), crlf, cr, or none"`
}

// SerialWriteOutput wraps WriteResult for MCP serialization.
type SerialWriteOutput struct {
	serialmon.WriteResult
}

// SerialMonitorWrite writes data to an actively monitored serial port.
func (s *DoctorService) SerialMonitorWrite(ctx context.Context, in SerialWriteInput) (*SerialWriteOutput, error) {
	port, err := s.resolvePort(ctx, in.Port)
	if err != nil {
		return nil, err
	}
	res, err := s.serial.WriteMonitor(ctx, serialmon.WriteRequest{
		Port:       port,
		Data:       in.Data,
		LineEnding: in.LineEnding,
	})
	if err != nil {
		return nil, err
	}
	return &SerialWriteOutput{WriteResult: res}, nil
}

// SerialResetInput configures serial_monitor_reset.
type SerialResetInput struct {
	Port    string `json:"port,omitempty" jsonschema:"Optional serial port name to reset; inferred when omitted"`
	Mode    string `json:"mode,omitempty" jsonschema:"Reset mode: esp32 (default), dtr, or rts"`
	PulseMS int    `json:"pulse_ms,omitempty" jsonschema:"Pulse duration in milliseconds (10-1000, default 100)"`
}

// SerialResetOutput wraps ResetResult for MCP serialization.
type SerialResetOutput struct {
	serialmon.ResetResult
}

// SerialMonitorReset pulses DTR/RTS modem control lines on an actively monitored serial port.
func (s *DoctorService) SerialMonitorReset(ctx context.Context, in SerialResetInput) (*SerialResetOutput, error) {
	port, err := s.resolvePort(ctx, in.Port)
	if err != nil {
		return nil, err
	}
	res, err := s.serial.ResetMonitor(ctx, serialmon.ResetRequest{
		Port:    port,
		Mode:    in.Mode,
		PulseMS: in.PulseMS,
	})
	if err != nil {
		return nil, err
	}
	return &SerialResetOutput{ResetResult: res}, nil
}

// SerialMonitorStop idempotently stops monitoring on a port.
func (s *DoctorService) SerialMonitorStop(ctx context.Context, in SerialStopInput) (*SerialStatusOutput, error) {
	port, err := s.resolvePort(ctx, in.Port)
	if err != nil {
		return nil, err
	}
	st, err := s.serial.StopMonitor(ctx, port)
	if err != nil {
		return nil, err
	}
	return &SerialStatusOutput{PortStatus: st}, nil
}

// SerialDiagnoseInput configures serial_diagnose.
type SerialDiagnoseInput struct {
	Port string `json:"port,omitempty" jsonschema:"Optional serial port name to diagnose; inferred when omitted"`
}

// SerialDiagnose runs boot-loop, wrong-baud, silence, and crash-marker heuristics.
func (s *DoctorService) SerialDiagnose(ctx context.Context, in SerialDiagnoseInput) (*serialmon.DiagnoseReport, error) {
	port, err := s.resolvePort(ctx, in.Port)
	if err != nil {
		return nil, err
	}
	rep := s.serial.Diagnose(port)
	return &rep, nil
}

// CrashDecodeInput configures crash_decode.
type CrashDecodeInput struct {
	SketchPath     string `json:"sketch_path,omitempty" jsonschema:"Optional workspace-confined sketch directory; omit for parse-only crash decoding without ELF symbolication"`
	CrashLog       string `json:"crash_log,omitempty" jsonschema:"Raw ESP32/ESP8266 crash log; if omitted, reads from port's serial buffer"`
	Port           string `json:"port,omitempty" jsonschema:"Serial port whose buffered logs to decode when crash_log is omitted"`
	BuildPath      string `json:"build_path,omitempty" jsonschema:"Optional build directory (workspace or extra read-only build root)"`
	ELFPath        string `json:"elf_path,omitempty" jsonschema:"Optional explicit .elf file path"`
	FQBN           string `json:"fqbn,omitempty" jsonschema:"Optional board FQBN hint"`
	ChipHint       string `json:"chip_hint,omitempty" jsonschema:"Optional chip hint (e.g., esp32s3, esp32c3)"`
	AllowStaleELF  bool   `json:"allow_stale_elf,omitempty" jsonschema:"Override stale-ELF guard and decode with a warning"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Optional addr2line timeout in seconds (max 60)"`
}

// WorkspaceFrameRef identifies a symbolicated crash frame whose source file was
// verified to exist inside an active workspace root.
type WorkspaceFrameRef struct {
	FrameIndex int    `json:"frame_index"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Function   string `json:"function"`
	FileURI    string `json:"file_uri"`
}

// CrashDecodeOutput wraps the crash decoder output with the log source used.
type CrashDecodeOutput struct {
	Source          string              `json:"source"`
	WorkspaceFrames []WorkspaceFrameRef `json:"workspace_frames,omitempty"`
	*crash.DecodeResult
}

// CrashDecode parses and optionally symbolicates an ESP32/ESP8266 crash dump from raw text or a monitored port buffer.
func (s *DoctorService) CrashDecode(ctx context.Context, in CrashDecodeInput) (*CrashDecodeOutput, error) {
	parseOnly := strings.TrimSpace(in.SketchPath) == ""
	var sketchAbs string
	var err error
	if parseOnly {
		if strings.TrimSpace(in.BuildPath) != "" || strings.TrimSpace(in.ELFPath) != "" {
			return nil, domain.NewError(
				domain.ErrValidation,
				"sketch_path is required when build_path or elf_path is provided for ELF symbolication",
				"Pass sketch_path alongside build_path/elf_path, or omit all three for parse-only crash decoding.",
			)
		}
	} else {
		sketchAbs, err = s.workspace.Resolve(in.SketchPath, fsguard.ResolveOpts{
			MustExist: true,
			MustBeDir: true,
			AllowRoot: true,
		})
		if err != nil {
			return nil, err
		}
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

	if parseOnly {
		parsed, parseErr := crash.Parse(crashLog, crash.ParseOptions{
			FQBN:     in.FQBN,
			ChipHint: in.ChipHint,
		})
		if parseErr != nil {
			return nil, parseErr
		}
		out := &CrashDecodeOutput{
			Source: source,
			DecodeResult: &crash.DecodeResult{
				Crash:        *parsed,
				Symbolicated: false,
				Hint:         "Parse-only mode (sketch_path omitted): compile the sketch via sketch_compile and pass sketch_path to symbolicate backtrace addresses with addr2line.",
				Warnings:     append([]string(nil), parsed.Warnings...),
			},
		}
		s.setLastCrash(out)
		return cloneCrashDecodeOutput(out), nil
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
	out := &CrashDecodeOutput{
		Source:          source,
		WorkspaceFrames: s.resolveWorkspaceFrames(sketchAbs, res),
		DecodeResult:    res,
	}
	s.setLastCrash(out)
	return cloneCrashDecodeOutput(out), nil
}

// MemoryReportInput configures memory_report.
type MemoryReportInput struct {
	SketchPath     string `json:"sketch_path,omitempty" jsonschema:"Workspace-confined sketch directory (required when compile=true or build_path is omitted)"`
	BuildPath      string `json:"build_path,omitempty" jsonschema:"Optional build directory containing .arduino-mcp-memory.json"`
	FQBN           string `json:"fqbn,omitempty" jsonschema:"Optional target board FQBN when compile=true; inferred when omitted"`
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
		if strings.TrimSpace(in.SketchPath) == "" {
			return nil, domain.NewError(
				domain.ErrValidation,
				"memory_report with compile=true requires sketch_path",
				"Provide sketch_path, or omit compile to read cached results.",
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
