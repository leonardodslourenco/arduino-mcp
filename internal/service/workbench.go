package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/crash"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
	"github.com/leonardodslourenco/arduino-mcp/internal/memreport"
)

const (
	maxWorkbenchWorkspaceRoots   = 8
	maxWorkbenchBuildDirsPerRoot = 32
	maxWorkbenchBuilds           = 16
	maxWorkbenchSectionsPerBuild = 24
	maxWorkbenchCores            = 50
	maxWorkbenchLibraries        = 50
	maxWorkbenchPorts            = 32
	maxWorkbenchCrashFrames      = 64
	maxWorkbenchSnapshotBytes    = 256 * 1024
	maxWorkbenchWarnings         = 16
)

// WorkbenchSnapshotInput configures open_workbench and workbench_refresh.
type WorkbenchSnapshotInput struct {
	Refresh bool `json:"refresh,omitempty" jsonschema:"Bypass cached CLI metadata and re-query arduino-cli directly"`
}

// WorkbenchBuildSummary combines a build's memory snapshot with optional manifest metadata.
type WorkbenchBuildSummary struct {
	BuildID       string                  `json:"build_id"`
	SketchRelPath string                  `json:"sketch_rel_path,omitempty"`
	WorkspaceRoot string                  `json:"workspace_root,omitempty"`
	FQBN          string                  `json:"fqbn"`
	BuildPath     string                  `json:"build_path,omitempty"`
	MeasuredAtUTC time.Time               `json:"measured_at_utc"`
	BuiltAtUTC    *time.Time              `json:"built_at_utc,omitempty"`
	ELFSizeBytes  int64                   `json:"elf_size_bytes,omitempty"`
	Flash         memreport.Usage         `json:"flash"`
	RAM           memreport.Usage         `json:"ram"`
	OverallStatus memreport.Status        `json:"overall_status"`
	Sections      []memreport.SectionSize `json:"sections,omitempty"`
	Warnings      []string                `json:"warnings,omitempty"`
}

// WorkbenchSnapshotOutput is the bounded SEP-1865 Workbench state payload (<= 256 KiB JSON).
type WorkbenchSnapshotOutput struct {
	GeneratedAtUTC time.Time                  `json:"generated_at_utc"`
	Demo           bool                       `json:"demo"`
	Environment    *EnvironmentCheckOutput    `json:"environment,omitempty"`
	Ports          []EnrichedPort             `json:"ports,omitempty"`
	Cores          []arduino.InstalledCore    `json:"cores,omitempty"`
	Libraries      []arduino.InstalledLibrary `json:"libraries,omitempty"`
	Builds         []WorkbenchBuildSummary    `json:"builds,omitempty"`
	LastCrash      *CrashDecodeOutput         `json:"last_crash,omitempty"`
	Warnings       []string                   `json:"warnings,omitempty"`
	Truncated      bool                       `json:"truncated,omitempty"`
}

func (s *DoctorService) setLastCrash(out *CrashDecodeOutput) {
	if s == nil {
		return
	}
	cp := cloneCrashDecodeOutput(out)
	s.lastCrashMu.Lock()
	s.lastCrash = cp
	s.lastCrashMu.Unlock()
}

func (s *DoctorService) getLastCrash() *CrashDecodeOutput {
	if s == nil {
		return nil
	}
	s.lastCrashMu.RLock()
	cp := cloneCrashDecodeOutput(s.lastCrash)
	s.lastCrashMu.RUnlock()
	return cp
}

func cloneCrashDecodeOutput(in *CrashDecodeOutput) *CrashDecodeOutput {
	if in == nil {
		return nil
	}
	out := &CrashDecodeOutput{
		Source: in.Source,
	}
	if len(in.WorkspaceFrames) > 0 {
		out.WorkspaceFrames = make([]WorkspaceFrameRef, len(in.WorkspaceFrames))
		copy(out.WorkspaceFrames, in.WorkspaceFrames)
	}
	if in.DecodeResult != nil {
		dr := *in.DecodeResult
		if in.DecodeResult.Frames != nil {
			dr.Frames = make([]crash.DecodedFrame, len(in.DecodeResult.Frames))
			copy(dr.Frames, in.DecodeResult.Frames)
		}
		if in.DecodeResult.Warnings != nil {
			dr.Warnings = make([]string, len(in.DecodeResult.Warnings))
			copy(dr.Warnings, in.DecodeResult.Warnings)
		}
		pc := in.DecodeResult.Crash
		if pc.CoreID != nil {
			v := *pc.CoreID
			pc.CoreID = &v
		}
		if pc.ExceptionCode != nil {
			v := *pc.ExceptionCode
			pc.ExceptionCode = &v
		}
		if pc.StarvingTasks != nil {
			pc.StarvingTasks = make([]string, len(in.DecodeResult.Crash.StarvingTasks))
			copy(pc.StarvingTasks, in.DecodeResult.Crash.StarvingTasks)
		}
		if pc.Registers != nil {
			pc.Registers = make(map[string]string, len(in.DecodeResult.Crash.Registers))
			for k, v := range in.DecodeResult.Crash.Registers {
				pc.Registers[k] = v
			}
		}
		if pc.Addresses != nil {
			pc.Addresses = make([]string, len(in.DecodeResult.Crash.Addresses))
			copy(pc.Addresses, in.DecodeResult.Crash.Addresses)
		}
		if pc.Warnings != nil {
			pc.Warnings = make([]string, len(in.DecodeResult.Crash.Warnings))
			copy(pc.Warnings, in.DecodeResult.Crash.Warnings)
		}
		dr.Crash = pc
		out.DecodeResult = &dr
	}
	return out
}

func (s *DoctorService) resolveWorkspaceFrames(sketchAbs string, res *crash.DecodeResult) []WorkspaceFrameRef {
	if s == nil || s.workspace == nil || res == nil || len(res.Frames) == 0 {
		return nil
	}
	var refs []WorkspaceFrameRef
	for _, f := range res.Frames {
		if !f.Resolved {
			continue
		}
		rawFile := strings.TrimSpace(f.File)
		if rawFile == "" || rawFile == "??" {
			continue
		}
		var resolved string
		var err error
		if filepath.IsAbs(rawFile) {
			resolved, err = s.workspace.Resolve(rawFile, fsguard.ResolveOpts{
				MustExist:  true,
				MustBeFile: true,
			})
		} else {
			if sketchAbs != "" {
				resolved, err = s.workspace.Resolve(filepath.Join(sketchAbs, rawFile), fsguard.ResolveOpts{
					MustExist:  true,
					MustBeFile: true,
				})
			} else {
				err = errors.New("no sketch root")
			}
			if err != nil {
				resolved, err = s.workspace.Resolve(rawFile, fsguard.ResolveOpts{
					MustExist:  true,
					MustBeFile: true,
				})
			}
		}
		if err != nil {
			continue
		}
		uri, uriErr := fsguard.FormatFileURI(resolved)
		if uriErr != nil {
			continue
		}
		refs = append(refs, WorkspaceFrameRef{
			FrameIndex: f.Index,
			File:       rawFile,
			Line:       f.Line,
			Function:   f.Function,
			FileURI:    uri,
		})
	}
	return refs
}

// WorkbenchSnapshot gathers environment status, boards, cores, libraries, recent build
// memory snapshots, and the cached last crash concurrently with graceful degradation
// and strict size/item budgets (<= 256 KiB JSON).
func (s *DoctorService) WorkbenchSnapshot(ctx context.Context, req WorkbenchSnapshotInput) (*WorkbenchSnapshotOutput, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, domain.WrapError(domain.ErrInternal, "workbench snapshot canceled", "", err)
	}

	out := &WorkbenchSnapshotOutput{
		GeneratedAtUTC: s.clock.Now().UTC(),
		Demo:           false,
	}

	wsRoots := s.workspace.Roots()
	var warnings []string
	if len(wsRoots) > maxWorkbenchWorkspaceRoots {
		warnings = append(warnings, fmt.Sprintf("workspace roots capped at %d of %d", maxWorkbenchWorkspaceRoots, len(wsRoots)))
		wsRoots = wsRoots[:maxWorkbenchWorkspaceRoots]
	}

	var (
		wg        sync.WaitGroup
		envOut    *EnvironmentCheckOutput
		envErr    error
		boardOut  *BoardListOutput
		boardErr  error
		coreOut   *CoreListOutput
		coreErr   error
		libOut    *LibListOutput
		libErr    error
		builds    []WorkbenchBuildSummary
		buildWarn []string
		lastCrash *CrashDecodeOutput
	)

	wg.Add(6)
	go func() {
		defer wg.Done()
		envOut, envErr = s.DoctorEnvironmentCheck(ctx, EnvironmentCheckInput{Refresh: req.Refresh})
	}()
	go func() {
		defer wg.Done()
		boardOut, boardErr = s.BoardList(ctx, BoardListInput{})
	}()
	go func() {
		defer wg.Done()
		coreOut, coreErr = s.CoreList(ctx, CoreListInput{Refresh: req.Refresh})
	}()
	go func() {
		defer wg.Done()
		libOut, libErr = s.LibList(ctx, LibListInput{})
	}()
	go func() {
		defer wg.Done()
		builds, buildWarn = scanBuildSnapshots(ctx, wsRoots)
	}()
	go func() {
		defer wg.Done()
		lastCrash = s.getLastCrash()
	}()
	wg.Wait()

	warnings = append(warnings, buildWarn...)

	if envErr != nil {
		warnings = append(warnings, fmt.Sprintf("environment check failed: %v", envErr))
	} else if envOut != nil {
		envCopy := *envOut
		if len(envCopy.WorkspaceRoots) > maxWorkbenchWorkspaceRoots {
			envCopy.WorkspaceRoots = append([]string(nil), envCopy.WorkspaceRoots[:maxWorkbenchWorkspaceRoots]...)
		}
		if len(envCopy.InstalledCores) > maxWorkbenchCores {
			envCopy.InstalledCores = cloneCores(envCopy.InstalledCores[:maxWorkbenchCores])
		}
		out.Environment = &envCopy
	}

	if boardErr != nil {
		warnings = append(warnings, fmt.Sprintf("board list unavailable: %v", boardErr))
	} else if boardOut != nil && len(boardOut.Ports) > 0 {
		ports := boardOut.Ports
		if len(ports) > maxWorkbenchPorts {
			warnings = append(warnings, fmt.Sprintf("ports capped at %d of %d", maxWorkbenchPorts, len(ports)))
			ports = ports[:maxWorkbenchPorts]
			out.Truncated = true
		}
		out.Ports = append([]EnrichedPort(nil), ports...)
	}

	if coreErr != nil {
		warnings = append(warnings, fmt.Sprintf("core list unavailable: %v", coreErr))
	} else if coreOut != nil && len(coreOut.Cores) > 0 {
		cores := coreOut.Cores
		if len(cores) > maxWorkbenchCores {
			warnings = append(warnings, fmt.Sprintf("cores capped at %d of %d", maxWorkbenchCores, len(cores)))
			cores = cores[:maxWorkbenchCores]
			out.Truncated = true
		}
		out.Cores = cloneCores(cores)
	}

	if libErr != nil {
		warnings = append(warnings, fmt.Sprintf("library list unavailable: %v", libErr))
	} else if libOut != nil && len(libOut.Libraries) > 0 {
		libs := libOut.Libraries
		if len(libs) > maxWorkbenchLibraries {
			warnings = append(warnings, fmt.Sprintf("libraries capped at %d of %d", maxWorkbenchLibraries, len(libs)))
			libs = libs[:maxWorkbenchLibraries]
			out.Truncated = true
		}
		out.Libraries = append([]arduino.InstalledLibrary(nil), libs...)
	}

	out.Builds = builds

	if lastCrash != nil {
		if lastCrash.DecodeResult != nil && len(lastCrash.Frames) > maxWorkbenchCrashFrames {
			warnings = append(warnings, fmt.Sprintf("crash frames capped at %d of %d", maxWorkbenchCrashFrames, len(lastCrash.Frames)))
			lastCrash.Frames = lastCrash.Frames[:maxWorkbenchCrashFrames]
			out.Truncated = true
		}
		if len(lastCrash.WorkspaceFrames) > 0 {
			filtered := make([]WorkspaceFrameRef, 0, min(len(lastCrash.WorkspaceFrames), maxWorkbenchCrashFrames))
			for _, wf := range lastCrash.WorkspaceFrames {
				if wf.FrameIndex >= 0 && wf.FrameIndex < maxWorkbenchCrashFrames {
					filtered = append(filtered, wf)
					if len(filtered) >= maxWorkbenchCrashFrames {
						break
					}
				}
			}
			lastCrash.WorkspaceFrames = filtered
		}
		out.LastCrash = lastCrash
	}

	if len(warnings) > 0 {
		out.Warnings = warnings
	}
	enforceWorkbenchBudget(out)
	return out, nil
}

func scanBuildSnapshots(ctx context.Context, wsRoots []string) ([]WorkbenchBuildSummary, []string) {
	var builds []WorkbenchBuildSummary
	var warnings []string

	for _, wsRoot := range wsRoots {
		if ctx != nil && ctx.Err() != nil {
			warnings = append(warnings, "build snapshot scan stopped due to context cancellation")
			break
		}
		rootBuilds, rootWarnings := scanWorkspaceBuildRoot(ctx, wsRoot)
		builds = append(builds, rootBuilds...)
		warnings = append(warnings, rootWarnings...)
	}

	sort.Slice(builds, func(i, j int) bool {
		if !builds[i].MeasuredAtUTC.Equal(builds[j].MeasuredAtUTC) {
			return builds[i].MeasuredAtUTC.After(builds[j].MeasuredAtUTC)
		}
		return builds[i].BuildID < builds[j].BuildID
	})
	if len(builds) > maxWorkbenchBuilds {
		warnings = append(warnings, fmt.Sprintf("returned builds capped at %d of %d", maxWorkbenchBuilds, len(builds)))
		builds = builds[:maxWorkbenchBuilds]
	}
	return builds, warnings
}

func scanWorkspaceBuildRoot(ctx context.Context, wsRoot string) ([]WorkbenchBuildSummary, []string) {
	var warnings []string
	rootHandle, err := os.OpenRoot(wsRoot)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("skipped unreadable workspace root %q", filepath.Base(wsRoot)))
		return nil, warnings
	}
	defer rootHandle.Close()

	mcpInfo, err := rootHandle.Lstat(".arduino-mcp")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		warnings = append(warnings, fmt.Sprintf("skipped unreadable .arduino-mcp in %q", filepath.Base(wsRoot)))
		return nil, warnings
	}
	if mcpInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !mcpInfo.IsDir() {
		warnings = append(warnings, fmt.Sprintf("skipped non-directory or symlink .arduino-mcp in %q", filepath.Base(wsRoot)))
		return nil, warnings
	}

	mcpRoot, err := rootHandle.OpenRoot(".arduino-mcp")
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("skipped unreadable .arduino-mcp in %q", filepath.Base(wsRoot)))
		return nil, warnings
	}
	defer mcpRoot.Close()

	buildInfo, err := mcpRoot.Lstat("build")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		warnings = append(warnings, fmt.Sprintf("skipped unreadable .arduino-mcp/build in %q", filepath.Base(wsRoot)))
		return nil, warnings
	}
	if buildInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !buildInfo.IsDir() {
		warnings = append(warnings, fmt.Sprintf("skipped non-directory or symlink .arduino-mcp/build in %q", filepath.Base(wsRoot)))
		return nil, warnings
	}

	buildRoot, err := mcpRoot.OpenRoot("build")
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("skipped unreadable .arduino-mcp/build in %q", filepath.Base(wsRoot)))
		return nil, warnings
	}
	defer buildRoot.Close()

	dirFile, err := buildRoot.Open(".")
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("skipped unreadable .arduino-mcp/build listing in %q", filepath.Base(wsRoot)))
		return nil, warnings
	}
	entries, err := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("skipped unreadable .arduino-mcp/build listing in %q", filepath.Base(wsRoot)))
		return nil, warnings
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})
	if len(entries) > maxWorkbenchBuildDirsPerRoot {
		warnings = append(warnings, fmt.Sprintf("build dir scan capped at %d of %d in %q", maxWorkbenchBuildDirsPerRoot, len(entries), filepath.Base(wsRoot)))
		entries = entries[:maxWorkbenchBuildDirsPerRoot]
	}

	var builds []WorkbenchBuildSummary
	for _, entry := range entries {
		if ctx != nil && ctx.Err() != nil {
			warnings = append(warnings, "build snapshot scan stopped due to context cancellation")
			break
		}
		name := entry.Name()
		summary, w, ok := readBuildSummaryFromRoot(buildRoot, name, wsRoot)
		warnings = append(warnings, w...)
		if ok {
			builds = append(builds, summary)
		}
	}
	return builds, warnings
}

func readBuildSummaryFromRoot(buildRoot *os.Root, dirName, wsRoot string) (WorkbenchBuildSummary, []string, bool) {
	var warnings []string
	info, err := buildRoot.Lstat(dirName)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("skipped unreadable build dir %q", dirName))
		return WorkbenchBuildSummary{}, warnings, false
	}
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !info.IsDir() {
		warnings = append(warnings, fmt.Sprintf("skipped non-directory or symlink build entry %q", dirName))
		return WorkbenchBuildSummary{}, warnings, false
	}

	subRoot, err := buildRoot.OpenRoot(dirName)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("skipped unreadable build dir %q", dirName))
		return WorkbenchBuildSummary{}, warnings, false
	}
	defer subRoot.Close()

	snap, err := memreport.ReadSnapshotFromRoot(subRoot, memreport.SnapshotFilename)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return WorkbenchBuildSummary{}, nil, false
		}
		warnings = append(warnings, fmt.Sprintf("skipped build %q memory snapshot: %v", dirName, err))
		return WorkbenchBuildSummary{}, warnings, false
	}

	sections := snap.Sections
	if len(sections) > maxWorkbenchSectionsPerBuild {
		sections = sections[:maxWorkbenchSectionsPerBuild]
		warnings = append(warnings, fmt.Sprintf("sections capped at %d for build %q", maxWorkbenchSectionsPerBuild, dirName))
	}
	if len(sections) > 0 {
		cp := make([]memreport.SectionSize, len(sections))
		copy(cp, sections)
		sections = cp
	}

	summary := WorkbenchBuildSummary{
		BuildID:       dirName,
		WorkspaceRoot: wsRoot,
		FQBN:          snap.FQBN,
		BuildPath:     snap.BuildPath,
		MeasuredAtUTC: snap.MeasuredAtUTC.UTC(),
		Flash:         snap.Flash,
		RAM:           snap.RAM,
		OverallStatus: snap.OverallStatus,
		Sections:      sections,
		Warnings:      append([]string(nil), snap.Warnings...),
	}

	manifest, mErr := artifacts.ReadManifestFromRoot(subRoot, artifacts.ManifestFilename)
	if mErr != nil {
		if !errors.Is(mErr, os.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf("ignored build %q manifest: %v", dirName, mErr))
		}
	} else if manifest != nil {
		summary.SketchRelPath = manifest.SketchRelPath
		t := manifest.BuiltAtUTC.UTC()
		summary.BuiltAtUTC = &t
		summary.ELFSizeBytes = manifest.ELFSizeBytes
	}

	return summary, warnings, true
}

func snapshotJSONSize(out *WorkbenchSnapshotOutput) int {
	b, err := json.Marshal(out)
	if err != nil {
		return maxWorkbenchSnapshotBytes + 1
	}
	return len(b)
}

func enforceWorkbenchBudget(out *WorkbenchSnapshotOutput) {
	if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
		return
	}
	out.Truncated = true
	const budgetMsg = "workbench snapshot trimmed to stay within 256 KiB JSON budget"
	appendUniqueWarning := func() {
		for _, w := range out.Warnings {
			if w == budgetMsg {
				return
			}
		}
		out.Warnings = append(out.Warnings, budgetMsg)
	}
	appendUniqueWarning()

	// 1. Drop detailed section tables from builds (preserving Flash/RAM totals and deltas).
	for i := range out.Builds {
		out.Builds[i].Sections = nil
	}
	if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
		return
	}

	// 2. Trim libraries progressively.
	for len(out.Libraries) > 0 {
		next := len(out.Libraries) / 2
		out.Libraries = out.Libraries[:next]
		if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
			return
		}
	}

	// 3. Trim cores progressively (both top-level and environment copy).
	for len(out.Cores) > 0 {
		next := len(out.Cores) / 2
		out.Cores = out.Cores[:next]
		if out.Environment != nil && len(out.Environment.InstalledCores) > next {
			out.Environment.InstalledCores = out.Environment.InstalledCores[:next]
		}
		if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
			return
		}
	}
	if out.Environment != nil && len(out.Environment.InstalledCores) > 0 {
		out.Environment.InstalledCores = nil
		if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
			return
		}
	}

	// 4. Trim oldest builds down to 0 if needed.
	for len(out.Builds) > 0 {
		out.Builds = out.Builds[:len(out.Builds)-1]
		if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
			return
		}
	}

	// 5. Trim crash excerpt and frames.
	if out.LastCrash != nil && out.LastCrash.DecodeResult != nil {
		if len(out.LastCrash.Crash.RawExcerpt) > 4096 {
			out.LastCrash.Crash.RawExcerpt = truncateUTF8(out.LastCrash.Crash.RawExcerpt, 4096)
			if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
				return
			}
		}
		for len(out.LastCrash.Frames) > 0 {
			next := len(out.LastCrash.Frames) / 2
			out.LastCrash.Frames = out.LastCrash.Frames[:next]
			if len(out.LastCrash.WorkspaceFrames) > next {
				out.LastCrash.WorkspaceFrames = out.LastCrash.WorkspaceFrames[:next]
			}
			if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
				return
			}
		}
		out.LastCrash.Crash.RawExcerpt = ""
		out.LastCrash.WorkspaceFrames = nil
		if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
			return
		}
	}

	// 6. Trim ports.
	for len(out.Ports) > 0 {
		out.Ports = out.Ports[:len(out.Ports)/2]
		if snapshotJSONSize(out) <= maxWorkbenchSnapshotBytes {
			return
		}
	}

	// 7. Bound warnings cleanly.
	if len(out.Warnings) > maxWorkbenchWarnings {
		out.Warnings = append(out.Warnings[:maxWorkbenchWarnings-1], budgetMsg)
	}
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// WorkbenchDemoData returns a deterministic, offline synthetic ESP32-S3 Workbench
// snapshot with Flash/RAM build deltas and a symbolicated Xtensa crash backtrace.
// Demo data never emits host disk paths or file:// URIs.
func (s *DoctorService) WorkbenchDemoData(ctx context.Context) (*WorkbenchSnapshotOutput, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, domain.WrapError(domain.ErrInternal, "workbench demo data canceled", "", err)
		}
	}

	genTime := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	build1Time := time.Date(2026, 12, 29, 11, 55, 0, 0, time.UTC)
	build2Time := time.Date(2026, 12, 29, 11, 30, 0, 0, time.UTC)
	coreID := 1
	excCode := 28
	flashDelta := int64(4192)
	flashDeltaPct := 0.32
	ramDelta := int64(1024)
	ramDeltaPct := 0.31
	flashDeltaPrev := int64(-2048)
	flashDeltaPctPrev := -0.16
	ramDeltaPrev := int64(-256)
	ramDeltaPctPrev := -0.08

	return &WorkbenchSnapshotOutput{
		GeneratedAtUTC: genTime,
		Demo:           true,
		Environment: &EnvironmentCheckOutput{
			OK:                 true,
			CLIBinary:          "arduino-cli (demo)",
			CLIDiscoverySource: "demo",
			CLIVersion:         "1.2.0",
			WorkspaceRoot:      "demo://esp32s3-telemetry",
			WorkspaceRoots:     []string{"demo://esp32s3-telemetry"},
			WorkspaceSource:    "demo",
			ActiveSessions:     1,
			InstalledCores: []arduino.InstalledCore{
				{ID: "esp32:esp32", InstalledVersion: "3.1.1", LatestVersion: "3.1.1", Name: "esp32"},
				{ID: "arduino:avr", InstalledVersion: "1.8.6", LatestVersion: "1.8.6", Name: "Arduino AVR Boards"},
			},
			ToolchainProbes: []ToolchainProbe{
				{Arch: domain.ArchESP32Xtensa, Found: true, Status: "found", Source: "demo", Version: "13.2.0"},
				{Arch: domain.ArchESP32RISCV, Found: true, Status: "found", Source: "demo", Version: "13.2.0"},
				{Arch: domain.ArchESP8266Xtensa, Found: false, Status: "not_installed", Hint: "Optional: install esp8266:esp8266 if debugging ESP8266 crashes."},
			},
		},
		Ports: []EnrichedPort{
			{
				Address:         "COM7",
				Label:           "USB Serial Device (COM7)",
				Protocol:        "serial",
				ProtocolLabel:   "Serial Port (USB)",
				Detected:        true,
				MonitorState:    domain.PortStateMonitoring,
				MonitorBaudRate: 115200,
				MonitorEntries:  184,
				MatchingBoards: []arduino.MatchingBoard{
					{Name: "ESP32S3 Dev Module", FQBN: "esp32:esp32:esp32s3"},
				},
			},
		},
		Cores: []arduino.InstalledCore{
			{ID: "esp32:esp32", InstalledVersion: "3.1.1", LatestVersion: "3.1.1", Name: "esp32"},
			{ID: "arduino:avr", InstalledVersion: "1.8.6", LatestVersion: "1.8.6", Name: "Arduino AVR Boards"},
		},
		Libraries: []arduino.InstalledLibrary{
			{Name: "ArduinoJson", Version: "7.2.1", Author: "Benoit Blanchon", Sentence: "An efficient and elegant JSON library for embedded C++."},
			{Name: "PubSubClient", Version: "2.8", Author: "Nick O'Leary", Sentence: "A client library for MQTT messaging."},
			{Name: "Adafruit BME280 Library", Version: "2.2.4", Author: "Adafruit", Sentence: "Arduino library for BME280 humidity & pressure sensors."},
		},
		Builds: []WorkbenchBuildSummary{
			{
				BuildID:       "demo-esp32s3-telemetry",
				SketchRelPath: "sketches/telemetry_node",
				FQBN:          "esp32:esp32:esp32s3",
				MeasuredAtUTC: build1Time,
				BuiltAtUTC:    &build1Time,
				ELFSizeBytes:  1428912,
				OverallStatus: memreport.StatusWarn,
				Flash: memreport.Usage{
					UsedBytes:  1065424,
					MaxBytes:   1310720,
					FreeBytes:  245296,
					UsedPct:    81.29,
					Status:     memreport.StatusWarn,
					DeltaBytes: &flashDelta,
					DeltaPct:   &flashDeltaPct,
					Source:     "sections",
				},
				RAM: memreport.Usage{
					UsedBytes:  148992,
					MaxBytes:   327680,
					FreeBytes:  178688,
					UsedPct:    45.47,
					Status:     memreport.StatusOK,
					DeltaBytes: &ramDelta,
					DeltaPct:   &ramDeltaPct,
					Source:     "sections",
				},
				Sections: []memreport.SectionSize{
					{Name: "text", Size: 842112, MaxSize: 1310720},
					{Name: "rodata", Size: 223312, MaxSize: 1310720},
					{Name: "data", Size: 42496, MaxSize: 327680},
					{Name: "bss", Size: 106496, MaxSize: 327680},
				},
			},
			{
				BuildID:       "demo-esp32s3-bootloader-sensor",
				SketchRelPath: "sketches/sensor_probe",
				FQBN:          "esp32:esp32:esp32s3",
				MeasuredAtUTC: build2Time,
				BuiltAtUTC:    &build2Time,
				ELFSizeBytes:  784320,
				OverallStatus: memreport.StatusOK,
				Flash: memreport.Usage{
					UsedBytes:  412672,
					MaxBytes:   1310720,
					FreeBytes:  898048,
					UsedPct:    31.48,
					Status:     memreport.StatusOK,
					DeltaBytes: &flashDeltaPrev,
					DeltaPct:   &flashDeltaPctPrev,
					Source:     "sections",
				},
				RAM: memreport.Usage{
					UsedBytes:  51200,
					MaxBytes:   327680,
					FreeBytes:  276480,
					UsedPct:    15.63,
					Status:     memreport.StatusOK,
					DeltaBytes: &ramDeltaPrev,
					DeltaPct:   &ramDeltaPctPrev,
					Source:     "sections",
				},
				Sections: []memreport.SectionSize{
					{Name: "text", Size: 334000, MaxSize: 1310720},
					{Name: "rodata", Size: 78672, MaxSize: 1310720},
					{Name: "data", Size: 18432, MaxSize: 327680},
					{Name: "bss", Size: 32768, MaxSize: 327680},
				},
			},
		},
		LastCrash: &CrashDecodeOutput{
			Source: "demo",
			DecodeResult: &crash.DecodeResult{
				Symbolicated:    true,
				Freshness:       artifacts.FreshnessFresh,
				ToolchainSource: "demo",
				Crash: crash.ParsedCrash{
					Type:            crash.CrashTypeGuruMeditation,
					Arch:            domain.ArchESP32Xtensa,
					ChipHint:        "esp32s3",
					CoreID:          &coreID,
					ExceptionCode:   &excCode,
					ExceptionReason: "LoadProhibited",
					ExceptionDetail: "Attempted to dereference NULL sensor handle (EXCVADDR=0x0000000c).",
					PC:              "0x420048a2",
					FaultAddr:       "0x0000000c",
					Registers: map[string]string{
						"PC":       "0x420048a2",
						"EXCVADDR": "0x0000000c",
						"A0":       "0x8200491c",
						"A1":       "0x3fceb4d0",
					},
					Addresses:        []string{"0x420048a2", "0x4200491c", "0x42005104", "0x4200a210"},
					AddressSource:    crash.AddressSourceBacktrace,
					ParseStatus:      crash.ParseStatusComplete,
					TotalCrashBlocks: 1,
					RawExcerpt: "Guru Meditation Error: Core  1 panic'ed (LoadProhibited). Exception was unhandled.\n" +
						"Core  1 register dump:\n" +
						"PC      : 0x420048a2  PS      : 0x00060a30  A0      : 0x8200491c  A1      : 0x3fceb4d0\n" +
						"EXCVADDR: 0x0000000c\n" +
						"Backtrace: 0x420048a2:0x3fceb4d0 0x4200491c:0x3fceb500 0x42005104:0x3fceb520 0x4200a210:0x3fceb550",
				},
				Frames: []crash.DecodedFrame{
					{Index: 0, Address: "0x420048a2", Function: "readBME280Sample(BME280Handle*)", File: "sketches/telemetry_node/sensor_bus.cpp", Line: 84, Resolved: true},
					{Index: 1, Address: "0x4200491c", Function: "publishTelemetryTick()", File: "sketches/telemetry_node/telemetry_node.ino", Line: 142, Resolved: true},
					{Index: 2, Address: "0x42005104", Function: "loop()", File: "sketches/telemetry_node/telemetry_node.ino", Line: 201, Resolved: true},
					{Index: 3, Address: "0x4200a210", Function: "loopTask(void*)", File: "cores/esp32/main.cpp", Line: 50, Resolved: true},
				},
				Hint: "Synthetic demo backtrace: inspect sensor_bus.cpp:84 for a null handle check before reading I2C registers.",
			},
		},
		Warnings: []string{"Displaying synthetic ESP32-S3 demo data (offline mode)."},
	}, nil
}
