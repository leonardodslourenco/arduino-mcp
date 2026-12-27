package crash

import (
	"context"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

const (
	// MaxCandidateAddresses caps the number of deduplicated addresses passed to addr2line.
	MaxCandidateAddresses = 64
	// MaxCrashLogBytes caps the trailing slice of crash log text processed by Parse.
	MaxCrashLogBytes = 1 * 1024 * 1024
	// MaxRawExcerptBytes caps the stored RawExcerpt inside ParsedCrash.
	MaxRawExcerptBytes = 16 * 1024
	// DefaultAddr2LineTimeout is applied when DecodeRequest.Timeout <= 0.
	DefaultAddr2LineTimeout = 15 * time.Second
	// DefaultAddr2LineMaxStdoutBytes caps addr2line stdout capture.
	DefaultAddr2LineMaxStdoutBytes = 2 * 1024 * 1024
	// DefaultAddr2LineMaxStderrBytes caps addr2line stderr capture.
	DefaultAddr2LineMaxStderrBytes = 512 * 1024
)

// CrashType classifies the detected crash or reset banner.
type CrashType string

const (
	CrashTypeUnknown          CrashType = "unknown"
	CrashTypeGuruMeditation   CrashType = "guru_meditation"
	CrashTypeESP8266Exception CrashType = "esp8266_exception"
	CrashTypeTaskWDT          CrashType = "task_wdt"
	CrashTypeInterruptWDT     CrashType = "interrupt_wdt"
	CrashTypeBrownout         CrashType = "brownout"
	CrashTypeHeapCorruption   CrashType = "heap_corruption"
	CrashTypeAssertFailed     CrashType = "assert_failed"
	CrashTypeESP8266SoftWDT   CrashType = "esp8266_soft_wdt"
	CrashTypeESP8266HWWDT     CrashType = "esp8266_hw_wdt"
)

// ParseStatus indicates whether a crash dump was complete or truncated/corrupted.
type ParseStatus string

const (
	ParseStatusComplete ParseStatus = "complete"
	ParseStatusPartial  ParseStatus = "partial"
)

// AddressSource describes where candidate code addresses were extracted from.
type AddressSource string

const (
	AddressSourceNone      AddressSource = "none"
	AddressSourceBacktrace AddressSource = "backtrace"
	AddressSourceStackScan AddressSource = "stack_scan"
	AddressSourceRegisters AddressSource = "registers"
)

// ParseOptions provides optional board context when parsing a raw crash log.
type ParseOptions struct {
	FQBN     string `json:"fqbn,omitempty"`
	ChipHint string `json:"chip_hint,omitempty"`
}

// ParsedCrash represents the structured extraction of the latest crash block from a log.
type ParsedCrash struct {
	Type               CrashType         `json:"type"`
	Arch               domain.Arch       `json:"arch"`
	ChipHint           string            `json:"chip_hint,omitempty"`
	CoreID             *int              `json:"core_id,omitempty"`
	ExceptionCode      *int              `json:"exception_code,omitempty"`
	ExceptionReason    string            `json:"exception_reason,omitempty"`
	ExceptionDetail    string            `json:"exception_detail,omitempty"`
	StarvingTasks      []string          `json:"starving_tasks,omitempty"`
	PC                 string            `json:"pc,omitempty"`
	FaultAddr          string            `json:"fault_addr,omitempty"`
	Registers          map[string]string `json:"registers,omitempty"`
	Addresses          []string          `json:"addresses,omitempty"`
	AddressSource      AddressSource     `json:"address_source"`
	CorruptedBacktrace bool              `json:"corrupted_backtrace,omitempty"`
	ParseStatus        ParseStatus       `json:"parse_status"`
	TotalCrashBlocks   int               `json:"total_crash_blocks"`
	Warnings           []string          `json:"warnings,omitempty"`
	RawExcerpt         string            `json:"raw_excerpt"`
}

// DecodedFrame represents one symbolicated (or unresolved) stack frame returned by addr2line.
type DecodedFrame struct {
	Index         int    `json:"index"`
	Address       string `json:"address"`
	Function      string `json:"function"`
	File          string `json:"file"`
	Line          int    `json:"line"`
	Inlined       bool   `json:"inlined,omitempty"`
	Discriminator int    `json:"discriminator,omitempty"`
	Resolved      bool   `json:"resolved"`
}

// DecodeRequest specifies inputs for freshness-gated crash decoding.
type DecodeRequest struct {
	CrashLog      string        `json:"crash_log"`
	SketchDir     string        `json:"sketch_dir"`
	BuildPath     string        `json:"build_path,omitempty"`
	ELFPath       string        `json:"elf_path,omitempty"`
	FQBN          string        `json:"fqbn,omitempty"`
	ChipHint      string        `json:"chip_hint,omitempty"`
	AllowStaleELF bool          `json:"allow_stale_elf,omitempty"`
	Timeout       time.Duration `json:"timeout,omitempty"`
}

// DecodeResult returns the parsed crash metadata plus optional symbolicated frames.
type DecodeResult struct {
	Crash            ParsedCrash               `json:"crash"`
	Symbolicated     bool                      `json:"symbolicated"`
	Frames           []DecodedFrame            `json:"frames,omitempty"`
	ELFPath          string                    `json:"elf_path,omitempty"`
	ELFSHA256        string                    `json:"elf_sha256,omitempty"`
	Freshness        artifacts.FreshnessStatus `json:"freshness,omitempty"`
	StaleELFAllowed  bool                      `json:"stale_elf_allowed,omitempty"`
	Addr2LinePath    string                    `json:"addr2line_path,omitempty"`
	ToolchainSource  string                    `json:"toolchain_source,omitempty"`
	ToolchainVersion string                    `json:"toolchain_version,omitempty"`
	Hint             string                    `json:"hint,omitempty"`
	Warnings         []string                  `json:"warnings,omitempty"`
}

// ToolchainRequest specifies the target architecture and optional manifest compiler hint.
type ToolchainRequest struct {
	Arch         domain.Arch `json:"arch"`
	ChipHint     string      `json:"chip_hint,omitempty"`
	CompilerPath string      `json:"compiler_path,omitempty"`
}

// ToolchainResolution describes a validated addr2line executable located under packages/.
type ToolchainResolution struct {
	Addr2LinePath string `json:"addr2line_path"`
	DataDir       string `json:"data_dir"`
	PackagesRoot  string `json:"packages_root"`
	Source        string `json:"source"`
	Version       string `json:"version,omitempty"`
}

// DataDirProvider supplies the configured Arduino data directory (e.g., from arduino-cli config dump).
type DataDirProvider interface {
	ArduinoDataDir(ctx context.Context) (string, error)
}

// DataDirProviderFunc adapts a function to the DataDirProvider interface.
type DataDirProviderFunc func(ctx context.Context) (string, error)

// ArduinoDataDir invokes f(ctx).
func (f DataDirProviderFunc) ArduinoDataDir(ctx context.Context) (string, error) {
	return f(ctx)
}

// ToolchainResolver resolves a validated addr2line binary for a target architecture.
type ToolchainResolver interface {
	Resolve(ctx context.Context, req ToolchainRequest) (*ToolchainResolution, error)
}

// Decoder parses and optionally symbolicates an embedded crash dump.
type Decoder interface {
	Decode(ctx context.Context, req DecodeRequest) (*DecodeResult, error)
}
