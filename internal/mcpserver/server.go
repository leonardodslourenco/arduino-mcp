package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/serialmon"
	"github.com/leonardodslourenco/arduino-mcp/internal/service"
	"github.com/leonardodslourenco/arduino-mcp/internal/webui"
)

const (
	serverName      = "arduino-mcp"
	serverTitle     = "Arduino MCP"
	defaultVersion  = "2.0.0"
	shutdownTimeout = 5 * time.Second
)

// Service defines the typed application operations exposed as MCP tools.
type Service interface {
	DoctorEnvironmentCheck(ctx context.Context, in service.EnvironmentCheckInput) (*service.EnvironmentCheckOutput, error)
	BoardList(ctx context.Context, in service.BoardListInput) (*service.BoardListOutput, error)
	BoardListAll(ctx context.Context, in service.BoardListAllInput) (*service.BoardListAllOutput, error)
	BoardDetails(ctx context.Context, in service.BoardDetailsInput) (*service.BoardDetailsOutput, error)
	CoreList(ctx context.Context, in service.CoreListInput) (*service.CoreListOutput, error)
	CoreInstall(ctx context.Context, in service.CoreInstallInput) (*service.CoreInstallOutput, error)
	LibList(ctx context.Context, in service.LibListInput) (*service.LibListOutput, error)
	LibSearch(ctx context.Context, in service.LibSearchInput) (*service.LibSearchOutput, error)
	LibInstall(ctx context.Context, in service.LibInstallInput) (*service.LibInstallOutput, error)
	SketchCompile(ctx context.Context, in service.CompileInput) (*service.CompileOutput, error)
	SketchUpload(ctx context.Context, in service.UploadInput) (*service.UploadOutput, error)
	SerialMonitorStart(ctx context.Context, in service.SerialStartInput) (*service.SerialStatusOutput, error)
	SerialMonitorRead(ctx context.Context, in service.SerialReadInput) (*service.SerialReadOutput, error)
	SerialMonitorWrite(ctx context.Context, in service.SerialWriteInput) (*service.SerialWriteOutput, error)
	SerialMonitorReset(ctx context.Context, in service.SerialResetInput) (*service.SerialResetOutput, error)
	SerialMonitorStop(ctx context.Context, in service.SerialStopInput) (*service.SerialStatusOutput, error)
	SerialDiagnose(ctx context.Context, in service.SerialDiagnoseInput) (*serialmon.DiagnoseReport, error)
	CrashDecode(ctx context.Context, in service.CrashDecodeInput) (*service.CrashDecodeOutput, error)
	MemoryReport(ctx context.Context, in service.MemoryReportInput) (*service.MemoryReportOutput, error)
	WorkbenchSnapshot(ctx context.Context, in service.WorkbenchSnapshotInput) (*service.WorkbenchSnapshotOutput, error)
	WorkbenchDemoData(ctx context.Context) (*service.WorkbenchSnapshotOutput, error)
}

// Options configures an MCP Server instance.
type Options struct {
	Version        string
	Logger         *slog.Logger
	WorkspaceRoots RootsUpdater
	UIProvider     webui.Provider
	OnShutdown     func(ctx context.Context) error
}

// Server wraps the official MCP Go SDK server and registers all arduino-mcp tools and resources.
type Server struct {
	mcp        *mcp.Server
	logger     *slog.Logger
	roots      *rootsSyncer
	uiProvider webui.Provider
	onShutdown func(ctx context.Context) error
}

// New constructs a Server and registers all 22 typed MCP tools plus the SEP-1865 Workbench resource.
func New(svc Service, opts Options) (*Server, error) {
	if svc == nil {
		return nil, domain.NewError(domain.ErrValidation, "service dependency is required", "")
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = defaultVersion
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	uiProvider := opts.UIProvider
	if uiProvider == nil {
		uiProvider = webui.EmbeddedProvider()
	}

	syncer := newRootsSyncer(opts.WorkspaceRoots, logger)
	m := mcp.NewServer(&mcp.Implementation{
		Name:    serverName,
		Title:   serverTitle,
		Version: version,
	}, &mcp.ServerOptions{
		Instructions: serverInstructions,
		InitializedHandler: func(_ context.Context, req *mcp.InitializedRequest) {
			if req != nil {
				syncer.trigger(req.Session)
			}
		},
		RootsListChangedHandler: func(_ context.Context, req *mcp.RootsListChangedRequest) {
			if req != nil {
				syncer.trigger(req.Session)
			}
		},
	})

	s := &Server{
		mcp:        m,
		logger:     logger,
		roots:      syncer,
		uiProvider: uiProvider,
		onShutdown: opts.OnShutdown,
	}

	registerWorkbenchResource(s)

	registerToolWithMeta(s, "doctor_environment_check", "Check arduino-cli version, data directory, workspace confinement, active serial sessions, and addr2line toolchains.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, workbenchInlineToolMeta(), false, svc.DoctorEnvironmentCheck)
	registerTool(s, "board_list", "List connected boards/ports enriched with active serial monitor ownership state.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, false, svc.BoardList)
	registerTool(s, "board_listall", "List compact board definitions provided by installed Arduino cores.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, false, svc.BoardListAll)
	registerTool(s, "board_details", "Show compact configuration options and programmers for a board FQBN.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, false, svc.BoardDetails)
	registerTool(s, "core_list", "List installed Arduino board platforms using the shared metadata cache.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, false, svc.CoreList)
	registerTool(s, "core_install", "Install an Arduino board core (packager:arch[@version]) with strict validation and safe env isolation.", &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(true),
	}, false, svc.CoreInstall)
	registerTool(s, "lib_list", "List installed Arduino libraries.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, false, svc.LibList)
	registerTool(s, "lib_search", "Search the Arduino Library Index with bounded, untrusted-framed output.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(true),
	}, true, svc.LibSearch)
	registerTool(s, "lib_install", "Install a library from the official Arduino Library Index (Name[@version]) with strict validation and safe env isolation.", &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(true),
	}, false, svc.LibInstall)
	registerTool(s, "sketch_compile", "Compile an Arduino sketch within the workspace, record its build manifest, and persist Flash/RAM usage.", &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, true, svc.SketchCompile)
	registerTool(s, "sketch_upload", "Upload firmware to a serial port with exclusive ownership coordination and optional post-upload monitor resume.", &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(true),
		IdempotentHint:  false,
		OpenWorldHint:   boolPtr(false),
	}, true, svc.SketchUpload)
	registerTool(s, "serial_monitor_start", "Start exclusive background serial monitoring on a port using a bounded ring buffer.", &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  false,
		OpenWorldHint:   boolPtr(false),
	}, false, svc.SerialMonitorStart)
	registerTool(s, "serial_monitor_read", "Read buffered serial monitor entries with monotonic cursor metadata, optional long-poll wait_ms, and until_pattern regex matching.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, true, svc.SerialMonitorRead)
	registerTool(s, "serial_monitor_write", "Write data with configurable line ending (lf, crlf, cr, none) to an actively monitored serial port.", &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  false,
		OpenWorldHint:   boolPtr(false),
	}, false, svc.SerialMonitorWrite)
	registerTool(s, "serial_monitor_reset", "Pulse DTR/RTS modem control lines (esp32, dtr, rts) to reset a board connected to an actively monitored serial port.", &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(true),
		IdempotentHint:  false,
		OpenWorldHint:   boolPtr(false),
	}, false, svc.SerialMonitorReset)
	registerTool(s, "serial_monitor_stop", "Idempotently stop serial monitoring on a port and release its OS handle.", &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, false, svc.SerialMonitorStop)
	registerTool(s, "serial_diagnose", "Run boot-loop, wrong-baud, serial-silence, and crash-marker heuristics on a monitored port.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, true, svc.SerialDiagnose)
	registerToolWithMeta(s, "crash_decode", "Parse and symbolicate ESP32/ESP8266 crash dumps from raw text or a monitored port buffer with ELF freshness checks.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, workbenchInlineToolMeta(), true, svc.CrashDecode)
	registerToolWithMeta(s, "memory_report", "Return Flash/RAM usage, threshold status, and build-to-build deltas (cached or compiled on demand).", &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, workbenchInlineToolMeta(), false, svc.MemoryReport)
	registerToolWithMeta(s, "open_workbench", "Open the interactive Arduino Workbench UI showing CLI readiness, boards, libraries, Flash/RAM deltas, and the latest crash backtrace.", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, openWorkbenchToolMeta(), true, svc.WorkbenchSnapshot)
	registerToolWithMeta(s, "workbench_refresh", "Refresh the Arduino Workbench snapshot (app-only).", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, workbenchAppOnlyToolMeta(), true, svc.WorkbenchSnapshot)
	registerToolWithMeta(s, "workbench_demo_data", "Return deterministic synthetic ESP32-S3 demo data for the Arduino Workbench UI (app-only).", &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}, workbenchAppOnlyToolMeta(), false, func(ctx context.Context, _ struct{}) (*service.WorkbenchSnapshotOutput, error) {
		return svc.WorkbenchDemoData(ctx)
	})

	return s, nil
}

// MCPServer returns the underlying official SDK server.
func (s *Server) MCPServer() *mcp.Server {
	return s.mcp
}

// Run serves MCP requests over transport until EOF, error, or context cancellation,
// cancels and waits for any in-flight MCP roots sync, then runs OnShutdown with a bounded 5s cleanup context.
func (s *Server) Run(ctx context.Context, transport mcp.Transport) error {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	s.roots.setRunContext(runCtx)
	defer func() {
		cancelRun()
		s.roots.stop()
		if s.onShutdown == nil {
			return
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := s.onShutdown(shutdownCtx); err != nil {
			s.logger.Error("shutdown cleanup returned error", "error", err)
		}
	}()
	return s.mcp.Run(runCtx, transport)
}

func boolPtr(v bool) *bool { return &v }

func registerTool[In any, Out any](
	s *Server,
	name string,
	description string,
	annotations *mcp.ToolAnnotations,
	untrusted bool,
	fn func(context.Context, In) (Out, error),
) {
	registerToolWithMeta(s, name, description, annotations, nil, untrusted, fn)
}

func registerToolWithMeta[In any, Out any](
	s *Server,
	name string,
	description string,
	annotations *mcp.ToolAnnotations,
	meta mcp.Meta,
	untrusted bool,
	fn func(context.Context, In) (Out, error),
) {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        name,
		Description: description,
		Annotations: annotations,
		Meta:        meta,
	}, func(ctx context.Context, req *mcp.CallToolRequest, input In) (callRes *mcp.CallToolResult, callOut any, callErr error) {
		defer func() {
			if r := recover(); r != nil {
				s.logger.Error("tool handler panic recovered",
					"tool", name,
					"panic", r,
					"stack", string(debug.Stack()),
				)
				callRes = s.toolErrorResult(name, untrusted, fmt.Errorf("panic recovered: %v", r))
				callOut = nil
				callErr = nil
			}
		}()
		var sess *mcp.ServerSession
		if req != nil {
			sess = req.Session
		}
		s.roots.ensureSynced(ctx, sess)
		out, err := fn(ctx, input)
		if err != nil {
			return s.toolErrorResult(name, untrusted, err), nil, nil
		}
		if untrusted {
			res, framedOut, frameErr := frameUntrustedOutput(name, out)
			if frameErr != nil {
				return s.toolErrorResult(name, untrusted, frameErr), nil, nil
			}
			return res, framedOut, nil
		}
		return nil, out, nil
	})
}

func (s *Server) toolErrorResult(toolName string, untrusted bool, err error) *mcp.CallToolResult {
	var docErr *domain.DoctorError
	if extracted, ok := domain.AsDoctorError(err); ok {
		docErr = cloneSanitizedDoctorError(extracted, untrusted)
	} else {
		s.logger.Error("unexpected tool error", "tool", toolName, "error", err)
		docErr = domain.NewError(
			domain.ErrInternal,
			"an unexpected internal error occurred",
			"Inspect server logs on stderr for diagnostic details.",
		)
	}

	payload, marshalErr := json.Marshal(docErr)
	if marshalErr != nil {
		payload = []byte(`{"code":"INTERNAL_ERROR","message":"failed to serialize tool error"}`)
	}
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{
			&mcp.TextContent{Text: stripBiDiRunes(string(payload))},
		},
	}
}
