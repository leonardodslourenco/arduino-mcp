package crash

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/leonardodslourenco/arduino-mcp/internal/artifacts"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

// MaxDecodedFrames caps the number of decoded frames parsed from addr2line output.
const MaxDecodedFrames = 512

var (
	addr2LineHeaderRe = regexp.MustCompile(`^(0x[0-9a-fA-F]{1,16}):\s*(.*)$`)
	discriminatorRe   = regexp.MustCompile(`\s*\(discriminator\s+(\d+)\)\s*$`)
)

// Addr2LineDecoder parses crash dumps, enforces ELF freshness checks, resolves an
// addr2line toolchain binary, and symbolicates validated candidate addresses.
type Addr2LineDecoder struct {
	artifactResolver artifacts.ElfArtifactResolver
	toolchain        ToolchainResolver
	runner           execx.CommandRunner
}

// NewAddr2LineDecoder constructs an Addr2LineDecoder with narrow injected dependencies.
func NewAddr2LineDecoder(
	artifactResolver artifacts.ElfArtifactResolver,
	toolchain ToolchainResolver,
	runner execx.CommandRunner,
) *Addr2LineDecoder {
	return &Addr2LineDecoder{
		artifactResolver: artifactResolver,
		toolchain:        toolchain,
		runner:           runner,
	}
}

// Decode executes the full freshness-gated crash decoding pipeline for req.
func (d *Addr2LineDecoder) Decode(ctx context.Context, req DecodeRequest) (*DecodeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if d == nil || d.artifactResolver == nil || d.toolchain == nil || d.runner == nil {
		return nil, domain.NewError(
			domain.ErrInternal,
			"crash decoder dependencies are not configured",
			"Ensure artifact resolver, toolchain resolver, and command runner are provided.",
		)
	}
	if strings.TrimSpace(req.CrashLog) == "" {
		return nil, domain.NewError(
			domain.ErrValidation,
			"crash_log must not be empty",
			"Provide serial log output containing an ESP32 or ESP8266 crash dump.",
		)
	}
	if req.FQBN != "" {
		if err := fsguard.ValidateFQBN(req.FQBN); err != nil {
			return nil, err
		}
	}

	parsed, err := Parse(req.CrashLog, ParseOptions{
		FQBN:     req.FQBN,
		ChipHint: req.ChipHint,
	})
	if err != nil {
		return nil, err
	}

	warnings := append([]string(nil), parsed.Warnings...)

	// Parse-only short-circuit: when no sketch/build/ELF path is supplied, return parsed crash without ELF lookup.
	if strings.TrimSpace(req.SketchDir) == "" && strings.TrimSpace(req.ELFPath) == "" && strings.TrimSpace(req.BuildPath) == "" {
		return &DecodeResult{
			Crash:        *parsed,
			Symbolicated: false,
			Hint:         "Parse-only mode (sketch_path omitted): compile the sketch via sketch_compile and pass sketch_path to symbolicate backtrace addresses with addr2line.",
			Warnings:     warnings,
		}, nil
	}

	// Zero-address short-circuit: never invoke addr2line with 0 addresses (it would block on stdin).
	if len(parsed.Addresses) == 0 {
		return &DecodeResult{
			Crash:        *parsed,
			Symbolicated: false,
			Warnings:     warnings,
		}, nil
	}

	elfRes, err := d.artifactResolver.Resolve(ctx, artifacts.ResolveELFRequest{
		SketchDir: req.SketchDir,
		BuildPath: req.BuildPath,
		ELFPath:   req.ELFPath,
		FQBN:      req.FQBN,
	})
	if err != nil {
		return nil, err
	}
	if elfRes == nil {
		return nil, domain.NewError(domain.ErrInternal, "artifact resolver returned nil result", "")
	}

	staleAllowed := false
	if elfRes.Freshness.IsStale() {
		if !req.AllowStaleELF {
			return nil, domain.NewError(
				domain.ErrStaleELF,
				fmt.Sprintf("refusing to decode crash against stale ELF artifact (%s)", elfRes.Freshness),
				"Recompile the sketch via sketch_compile, or pass allow_stale_elf: true to override.",
			).WithDetails(map[string]any{
				"freshness":      elfRes.Freshness,
				"elf_path":       elfRes.ELFPath,
				"build_path":     elfRes.BuildPath,
				"manifest_fqbn":  elfRes.ManifestFQBN,
				"requested_fqbn": req.FQBN,
				"modified_files": elfRes.ModifiedFiles,
				"added_files":    elfRes.AddedFiles,
				"deleted_files":  elfRes.DeletedFiles,
			})
		}
		staleAllowed = true
		warnings = append(warnings, formatStaleOverrideWarning(elfRes))
	}
	if elfRes.Warning != "" {
		warnings = append(warnings, elfRes.Warning)
	}

	// Refine missing arch/chip hints using the manifest FQBN when available.
	if elfRes.ManifestFQBN != "" {
		mArch, mChip := InferArchAndChipFromFQBN(elfRes.ManifestFQBN)
		if parsed.Arch == domain.ArchUnknown && mArch != domain.ArchUnknown {
			parsed.Arch = mArch
		}
		if parsed.ChipHint == "" && mChip != "" {
			parsed.ChipHint = normalizeChipHint(mChip)
		}
	}

	tcRes, err := d.toolchain.Resolve(ctx, ToolchainRequest{
		Arch:         parsed.Arch,
		ChipHint:     parsed.ChipHint,
		CompilerPath: elfRes.CompilerPath,
	})
	if err != nil {
		return nil, err
	}
	if tcRes == nil {
		return nil, domain.NewError(domain.ErrInternal, "toolchain resolver returned nil result", "")
	}

	// Defense-in-depth validation before building argv for addr2line.
	addrs := parsed.Addresses
	if len(addrs) > MaxCandidateAddresses {
		return nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("candidate address count %d exceeds maximum of %d", len(addrs), MaxCandidateAddresses),
			"Limit candidate addresses to 64 or fewer.",
		)
	}
	for _, addr := range addrs {
		if err := fsguard.ValidateHexAddr(addr); err != nil {
			return nil, err
		}
	}

	args := make([]string, 0, 3+len(addrs))
	args = append(args, "-pfiaC", "-e", elfRes.ELFPath)
	args = append(args, addrs...)

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultAddr2LineTimeout
	}

	cmdRes, err := d.runner.Run(ctx, execx.CommandSpec{
		Binary:         tcRes.Addr2LinePath,
		Args:           args,
		Timeout:        timeout,
		MaxStdoutBytes: DefaultAddr2LineMaxStdoutBytes,
		MaxStderrBytes: DefaultAddr2LineMaxStderrBytes,
	})
	if err != nil {
		if domain.IsCode(err, domain.ErrCLINotFound) {
			return nil, domain.WrapError(
				domain.ErrToolchainNotFound,
				fmt.Sprintf("addr2line executable %q could not be executed", tcRes.Addr2LinePath),
				"Reinstall the matching board core via `arduino-cli core install`.",
				err,
			).WithDetails(map[string]any{
				"addr2line_path": tcRes.Addr2LinePath,
				"elf_path":       elfRes.ELFPath,
			})
		}
		return nil, err
	}

	if cmdRes.StdoutTruncated {
		return nil, domain.NewError(
			domain.ErrOutputTruncated,
			fmt.Sprintf("addr2line output exceeded %d bytes", DefaultAddr2LineMaxStdoutBytes),
			"Decode fewer addresses or inspect the ELF binary manually.",
		).WithDetails(map[string]any{
			"addr2line_path": tcRes.Addr2LinePath,
			"elf_path":       elfRes.ELFPath,
		})
	}
	if cmdRes.ExitCode != 0 {
		return nil, domain.NewError(
			domain.ErrInternal,
			fmt.Sprintf("addr2line exited with status %d", cmdRes.ExitCode),
			"Verify that the ELF binary matches the selected board architecture and toolchain.",
		).WithDetails(map[string]any{
			"exit_code":      cmdRes.ExitCode,
			"stderr":         strings.TrimSpace(string(cmdRes.Stderr)),
			"addr2line_path": tcRes.Addr2LinePath,
			"elf_path":       elfRes.ELFPath,
		})
	}

	frames, truncated := parseAddr2LineOutput(string(cmdRes.Stdout))
	if truncated {
		warnings = append(warnings, fmt.Sprintf("Decoded frames truncated to maximum limit of %d.", MaxDecodedFrames))
	}
	return &DecodeResult{
		Crash:            *parsed,
		Symbolicated:     len(frames) > 0,
		Frames:           frames,
		ELFPath:          elfRes.ELFPath,
		ELFSHA256:        elfRes.ELFSHA256,
		Freshness:        elfRes.Freshness,
		StaleELFAllowed:  staleAllowed,
		Addr2LinePath:    tcRes.Addr2LinePath,
		ToolchainSource:  tcRes.Source,
		ToolchainVersion: tcRes.Version,
		Warnings:         warnings,
	}, nil
}

func formatStaleOverrideWarning(elfRes *artifacts.ELFResolution) string {
	var parts []string
	if len(elfRes.ModifiedFiles) > 0 {
		parts = append(parts, "modified=["+strings.Join(elfRes.ModifiedFiles, ", ")+"]")
	}
	if len(elfRes.AddedFiles) > 0 {
		parts = append(parts, "added=["+strings.Join(elfRes.AddedFiles, ", ")+"]")
	}
	if len(elfRes.DeletedFiles) > 0 {
		parts = append(parts, "deleted=["+strings.Join(elfRes.DeletedFiles, ", ")+"]")
	}
	if len(parts) > 0 {
		return fmt.Sprintf("Decoded against stale ELF (%s; %s) because allow_stale_elf=true.", elfRes.Freshness, strings.Join(parts, "; "))
	}
	return fmt.Sprintf("Decoded against stale ELF (%s) because allow_stale_elf=true.", elfRes.Freshness)
}

func parseAddr2LineOutput(stdout string) ([]DecodedFrame, bool) {
	var frames []DecodedFrame
	lastAddr := ""
	truncated := false

	for rem := stdout; len(rem) > 0; {
		var rawLine string
		idx := strings.IndexAny(rem, "\r\n")
		if idx < 0 {
			rawLine = rem
			rem = ""
		} else {
			rawLine = rem[:idx]
			if rem[idx] == '\r' && idx+1 < len(rem) && rem[idx+1] == '\n' {
				rem = rem[idx+2:]
			} else {
				rem = rem[idx+1:]
			}
		}

		if strings.TrimSpace(rawLine) == "" {
			continue
		}
		trimmedLeft := strings.TrimLeft(rawLine, " \t")

		inlined := false
		addr := lastAddr
		body := ""

		if strings.HasPrefix(trimmedLeft, "(inlined by)") {
			inlined = true
			body = strings.TrimSpace(strings.TrimPrefix(trimmedLeft, "(inlined by)"))
		} else if m := addr2LineHeaderRe.FindStringSubmatch(strings.TrimSpace(rawLine)); len(m) == 3 {
			addr = normalizeOutputAddr(m[1])
			lastAddr = addr
			body = strings.TrimSpace(m[2])
		} else {
			// Skip unrecognized decorative output lines.
			continue
		}

		if len(frames) >= MaxDecodedFrames {
			truncated = true
			break
		}

		fn, file, lineNum, disc := parseFuncAndLocation(body)
		resolved := (fn != "" && fn != "??") || (file != "" && file != "??") || lineNum > 0

		frames = append(frames, DecodedFrame{
			Index:         len(frames),
			Address:       addr,
			Function:      fn,
			File:          file,
			Line:          lineNum,
			Inlined:       inlined,
			Discriminator: disc,
			Resolved:      resolved,
		})
	}

	return frames, truncated
}

func normalizeOutputAddr(raw string) string {
	s := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "0x"), "0X")
	val, err := strconv.ParseUint(s, 16, 64)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	return fmt.Sprintf("0x%08x", uint32(val))
}

func parseFuncAndLocation(body string) (fn, file string, lineNum, disc int) {
	if m := discriminatorRe.FindStringSubmatch(body); len(m) == 2 {
		if d, err := strconv.Atoi(m[1]); err == nil {
			disc = d
		}
		body = strings.TrimSpace(body[:len(body)-len(m[0])])
	}

	loc := ""
	if idx := strings.LastIndex(body, " at "); idx >= 0 {
		fn = strings.TrimSpace(body[:idx])
		loc = strings.TrimSpace(body[idx+len(" at "):])
	} else {
		// Handle "?? ??:0" / "?? ??:?" emitted without " at ".
		trimmed := strings.TrimSpace(body)
		if idx := strings.LastIndexAny(trimmed, " \t"); idx >= 0 {
			candidateLoc := strings.TrimSpace(trimmed[idx+1:])
			if strings.ContainsRune(candidateLoc, ':') {
				fn = strings.TrimSpace(trimmed[:idx])
				loc = candidateLoc
			} else {
				fn = trimmed
			}
		} else {
			fn = trimmed
		}
	}

	file, lineNum = splitFileAndLine(loc)
	return fn, file, lineNum, disc
}

func splitFileAndLine(loc string) (string, int) {
	if loc == "" {
		return "", 0
	}
	colon := strings.LastIndexByte(loc, ':')
	if colon < 0 {
		return loc, 0
	}
	// Preserve Windows drive letters (e.g., "C:\path\file.ino" without trailing :line).
	if colon == 1 && isASCIILetter(loc[0]) && (len(loc) == 2 || loc[2] == '\\' || loc[2] == '/') {
		return loc, 0
	}

	filePart := loc[:colon]
	linePart := strings.TrimSpace(loc[colon+1:])
	if linePart == "?" || linePart == "" {
		return filePart, 0
	}
	n, err := strconv.Atoi(linePart)
	if err != nil {
		// Non-numeric suffix; avoid corrupting path.
		return loc, 0
	}
	return filePart, n
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
