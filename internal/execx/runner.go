package execx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

const (
	// DefaultTimeout is applied when CommandSpec.Timeout <= 0.
	DefaultTimeout = 60 * time.Second
	// DefaultMaxStdoutBytes is applied when CommandSpec.MaxStdoutBytes <= 0.
	DefaultMaxStdoutBytes = 2 * 1024 * 1024
	// DefaultMaxStderrBytes is applied when CommandSpec.MaxStderrBytes <= 0.
	DefaultMaxStderrBytes = 2 * 1024 * 1024
)

var disallowedShells = map[string]struct{}{
	"cmd":            {},
	"cmd.exe":        {},
	"sh":             {},
	"sh.exe":         {},
	"bash":           {},
	"bash.exe":       {},
	"zsh":            {},
	"zsh.exe":        {},
	"dash":           {},
	"dash.exe":       {},
	"ash":            {},
	"ash.exe":        {},
	"ksh":            {},
	"ksh.exe":        {},
	"csh":            {},
	"csh.exe":        {},
	"tcsh":           {},
	"tcsh.exe":       {},
	"fish":           {},
	"fish.exe":       {},
	"powershell":     {},
	"powershell.exe": {},
	"pwsh":           {},
	"pwsh.exe":       {},
	"wscript":        {},
	"wscript.exe":    {},
	"cscript":        {},
	"cscript.exe":    {},
	"mshta":          {},
	"mshta.exe":      {},
	"wsl":            {},
	"wsl.exe":        {},
}

var windowsEnvAllowlist = map[string]struct{}{
	"PATH":                   {},
	"SYSTEMROOT":             {},
	"WINDIR":                 {},
	"TEMP":                   {},
	"TMP":                    {},
	"LOCALAPPDATA":           {},
	"APPDATA":                {},
	"USERPROFILE":            {},
	"HOMEDRIVE":              {},
	"HOMEPATH":               {},
	"PATHEXT":                {},
	"PROGRAMFILES":           {},
	"PROGRAMFILES(X86)":      {},
	"NUMBER_OF_PROCESSORS":   {},
	"PROCESSOR_ARCHITECTURE": {},
}

var unixEnvAllowlist = map[string]struct{}{
	"PATH":            {},
	"HOME":            {},
	"TMPDIR":          {},
	"USER":            {},
	"LANG":            {},
	"LC_ALL":          {},
	"XDG_CACHE_HOME":  {},
	"XDG_CONFIG_HOME": {},
	"XDG_DATA_HOME":   {},
}

// CommandSpec describes a direct, non-shell subprocess execution.
type CommandSpec struct {
	Binary         string
	Args           []string
	Dir            string
	EnvOverrides   map[string]string
	Timeout        time.Duration
	MaxStdoutBytes int
	MaxStderrBytes int
}

// CommandResult captures bounded output and timing metadata from a subprocess run.
type CommandResult struct {
	Stdout          []byte
	Stderr          []byte
	ExitCode        int
	Duration        time.Duration
	StdoutTruncated bool
	StderrTruncated bool
	TimedOut        bool
}

// CommandRunner executes external binaries safely without invoking a shell.
type CommandRunner interface {
	Run(ctx context.Context, spec CommandSpec) (CommandResult, error)
}

// OSRunner executes subprocesses using os/exec with allowlisted environments,
// bounded output buffers, timeouts, and OS child-tree termination.
type OSRunner struct {
	clock domain.Clock
}

// NewOSRunner returns an OSRunner using the provided clock (or RealClock when nil).
func NewOSRunner(clock domain.Clock) *OSRunner {
	if clock == nil {
		clock = domain.RealClock{}
	}
	return &OSRunner{clock: clock}
}

// Run executes spec directly via exec.CommandContext (never through a shell).
// A normal non-zero exit code is reported in CommandResult.ExitCode with a nil error;
// infrastructure errors (missing binary, timeout, cancellation, validation) return a DoctorError.
func (r *OSRunner) Run(ctx context.Context, spec CommandSpec) (CommandResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSpec(spec); err != nil {
		return CommandResult{}, err
	}

	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxStdout := spec.MaxStdoutBytes
	if maxStdout <= 0 {
		maxStdout = DefaultMaxStdoutBytes
	}
	maxStderr := spec.MaxStderrBytes
	if maxStderr <= 0 {
		maxStderr = DefaultMaxStderrBytes
	}

	env, err := buildSafeEnv(os.Environ(), spec.EnvOverrides, runtime.GOOS)
	if err != nil {
		return CommandResult{}, err
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stdoutBuf := NewLimitedBuffer(maxStdout)
	stderrBuf := NewLimitedBuffer(maxStderr)

	cmd := exec.CommandContext(runCtx, spec.Binary, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = env
	cmd.Stdin = nil
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	afterStart, cleanup, treeErr := setupProcessTree(cmd)
	if treeErr != nil {
		return CommandResult{}, domain.WrapError(
			domain.ErrInternal,
			fmt.Sprintf("failed to initialize process-tree isolation for %q", binaryBaseName(spec.Binary)),
			"",
			treeErr,
		)
	}
	defer cleanup()

	startTime := r.clock.Now()
	if err := cmd.Start(); err != nil {
		res := CommandResult{Duration: r.clock.Now().Sub(startTime)}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			res.TimedOut = true
			res.ExitCode = -1
			return res, domain.WrapError(
				domain.ErrTimeout,
				fmt.Sprintf("command %q timed out before start after %s", binaryBaseName(spec.Binary), timeout),
				"Check for hung hardware/ports or increase the command timeout if appropriate.",
				runCtx.Err(),
			)
		}
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return res, domain.WrapError(
				domain.ErrCLINotFound,
				fmt.Sprintf("executable %q not found", spec.Binary),
				"Verify that the binary is installed and available on PATH.",
				err,
			)
		}
		return res, domain.WrapError(
			domain.ErrInternal,
			fmt.Sprintf("failed to start executable %q", spec.Binary),
			"Verify executable permissions and path validity.",
			err,
		)
	}

	if attachErr := afterStart(cmd); attachErr != nil {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		cleanup()
		return CommandResult{
			Duration: r.clock.Now().Sub(startTime),
			ExitCode: -1,
		}, domain.WrapError(
			domain.ErrInternal,
			fmt.Sprintf("failed to bind subprocess %q to process-tree cleanup", binaryBaseName(spec.Binary)),
			"",
			attachErr,
		)
	}
	waitErr := cmd.Wait()
	// Terminate any lingering grandchildren in the job/process group immediately after Wait.
	cleanup()

	res := CommandResult{
		Stdout:          stdoutBuf.TakeBytes(),
		Stderr:          stderrBuf.TakeBytes(),
		Duration:        r.clock.Now().Sub(startTime),
		StdoutTruncated: stdoutBuf.Truncated(),
		StderrTruncated: stderrBuf.Truncated(),
	}

	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = -1
		return res, domain.WrapError(
			domain.ErrTimeout,
			fmt.Sprintf("command %q timed out after %s", binaryBaseName(spec.Binary), timeout),
			"Check for hung hardware/ports or increase the command timeout if appropriate.",
			runCtx.Err(),
		)
	}
	if ctx.Err() != nil {
		res.ExitCode = -1
		return res, domain.WrapError(
			domain.ErrInternal,
			fmt.Sprintf("command %q canceled", binaryBaseName(spec.Binary)),
			"",
			ctx.Err(),
		)
	}

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		res.ExitCode = -1
		return res, domain.WrapError(
			domain.ErrInternal,
			fmt.Sprintf("command %q failed unexpectedly", binaryBaseName(spec.Binary)),
			"",
			waitErr,
		)
	}

	return res, nil
}

// ValidateBinarySafety rejects empty, whitespace-padded, control-character,
// shell, and platform-disallowed script/batch shim targets.
func ValidateBinarySafety(binary string) error {
	if strings.TrimSpace(binary) == "" {
		return domain.NewError(
			domain.ErrValidation,
			"command binary must not be empty",
			"Specify the exact executable path or binary name.",
		)
	}
	if binary != strings.TrimSpace(binary) {
		return domain.NewError(
			domain.ErrValidation,
			"command binary must not have leading or trailing whitespace",
			"Provide the exact executable path or binary name without surrounding whitespace.",
		)
	}
	if hasControlChar(binary) {
		return domain.NewError(
			domain.ErrValidation,
			"command binary contains control characters",
			"Provide a valid executable name or path.",
		)
	}
	base := strings.ToLower(binaryBaseName(binary))
	if _, forbidden := disallowedShells[base]; forbidden {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("shell execution via %q is forbidden", base),
			"Invoke the target executable directly with an explicit argument slice.",
		)
	}
	return validateBinaryTarget(binary)
}

func validateSpec(spec CommandSpec) error {
	if err := ValidateBinarySafety(spec.Binary); err != nil {
		return err
	}
	for i, arg := range spec.Args {
		if strings.ContainsRune(arg, '\x00') {
			return domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("command argument at index %d contains a NUL byte", i),
				"Remove NUL bytes from command arguments.",
			)
		}
	}
	if strings.ContainsRune(spec.Dir, '\x00') {
		return domain.NewError(
			domain.ErrValidation,
			"working directory contains a NUL byte",
			"Provide a clean working directory path.",
		)
	}
	for k, v := range spec.EnvOverrides {
		if k == "" || strings.ContainsRune(k, '=') || strings.ContainsRune(k, '\x00') {
			return domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("invalid environment variable key %q", k),
				"Environment keys must be non-empty and must not contain '=' or NUL.",
			)
		}
		if strings.ContainsRune(v, '\x00') {
			return domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("environment variable %q contains a NUL byte", k),
				"Remove NUL bytes from environment values.",
			)
		}
	}
	return nil
}

func buildSafeEnv(inherited []string, overrides map[string]string, goos string) ([]string, error) {
	isWin := goos == "windows"
	allowlist := unixEnvAllowlist
	if isWin {
		allowlist = windowsEnvAllowlist
	}

	type entry struct {
		key string
		val string
	}
	merged := make(map[string]entry)

	normKey := func(k string) string {
		if isWin {
			return strings.ToUpper(k)
		}
		return k
	}

	for _, kv := range inherited {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := kv[:idx]
		v := kv[idx+1:]
		nk := normKey(k)
		if _, ok := allowlist[nk]; ok {
			merged[nk] = entry{key: k, val: v}
		}
	}

	for k, v := range overrides {
		nk := normKey(k)
		merged[nk] = entry{key: k, val: v}
	}

	keys := make([]string, 0, len(merged))
	for nk := range merged {
		keys = append(keys, nk)
	}
	sort.Strings(keys)

	result := make([]string, 0, len(keys))
	for _, nk := range keys {
		e := merged[nk]
		result = append(result, e.key+"="+e.val)
	}
	return result, nil
}

func binaryBaseName(p string) string {
	idx := strings.LastIndexAny(p, `/\`)
	if idx >= 0 {
		return p[idx+1:]
	}
	return p
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
