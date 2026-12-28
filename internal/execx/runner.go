package execx

import (
	"context"
	"errors"
	"fmt"
	"io"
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

	streamErrorPrefixCap = 64 * 1024
	streamErrorDrainCap  = 64 * 1024
)

var errStreamLimitExceeded = errors.New("stream stdout byte limit exceeded")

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

const (
	blockedUnsafeInstallEnv  = "ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL"
	updaterNotificationEnv   = "ARDUINO_UPDATER_ENABLE_NOTIFICATION"
	updaterNotificationValue = "false"
)

var sharedEnvAllowlist = map[string]struct{}{
	"ARDUINO_CONFIG_FILE":                           {},
	"ARDUINO_DIRECTORIES_DATA":                      {},
	"ARDUINO_DIRECTORIES_DOWNLOADS":                 {},
	"ARDUINO_DIRECTORIES_USER":                      {},
	"ARDUINO_DIRECTORIES_BUILTIN_LIBRARIES":         {},
	"ARDUINO_BUILD_CACHE_PATH":                      {},
	"ARDUINO_BUILD_CACHE_COMPILATIONS_BEFORE_PURGE": {},
	"ARDUINO_BUILD_CACHE_TTL":                       {},
	"ARDUINO_NETWORK_PROXY":                         {},
	"ARDUINO_NETWORK_CONNECTION_TIMEOUT":            {},
	"ARDUINO_LOCALE":                                {},
	"HTTP_PROXY":                                    {},
	"HTTPS_PROXY":                                   {},
	"NO_PROXY":                                      {},
}

var windowsEnvAllowlist = map[string]struct{}{
	"PATH":                   {},
	"SYSTEMROOT":             {},
	"SYSTEMDRIVE":            {},
	"WINDIR":                 {},
	"TEMP":                   {},
	"TMP":                    {},
	"LOCALAPPDATA":           {},
	"APPDATA":                {},
	"PROGRAMDATA":            {},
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
	"http_proxy":      {},
	"https_proxy":     {},
	"no_proxy":        {},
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

// StreamingCommandRunner is an optional extension of CommandRunner that streams
// subprocess stdout to consumeStdout instead of buffering all stdout bytes in RAM.
type StreamingCommandRunner interface {
	RunStream(ctx context.Context, spec CommandSpec, consumeStdout func(io.Reader) error) (CommandResult, error)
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

	timeout, maxStdout, maxStderr := normalizeSpecLimits(spec)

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
		return r.handleStartError(spec, timeout, runCtx, startTime, err)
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

// RunStream executes spec directly via exec.CommandContext (never through a shell)
// and streams stdout to consumeStdout instead of buffering all stdout bytes in RAM.
// It enforces MaxStdoutBytes as a hard streamed cap while teeing the first 64 KiB
// into CommandResult.Stdout for non-zero exit diagnostics.
func (r *OSRunner) RunStream(ctx context.Context, spec CommandSpec, consumeStdout func(io.Reader) error) (CommandResult, error) {
	if consumeStdout == nil {
		return CommandResult{}, domain.NewError(
			domain.ErrValidation,
			"stdout stream consumer must not be nil",
			"Provide a non-nil consumeStdout callback or use Run for buffered execution.",
		)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSpec(spec); err != nil {
		return CommandResult{}, err
	}

	timeout, maxStdout, maxStderr := normalizeSpecLimits(spec)

	env, err := buildSafeEnv(os.Environ(), spec.EnvOverrides, runtime.GOOS)
	if err != nil {
		return CommandResult{}, err
	}

	// Separate timeoutCtx from execCtx so internal aborts (truncation or consumer error)
	// remain distinguishable from real timeouts and caller cancellations.
	timeoutCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()
	execCtx, cancelExec := context.WithCancel(timeoutCtx)
	defer cancelExec()

	stderrBuf := NewLimitedBuffer(maxStderr)
	prefixCap := streamErrorPrefixCap
	if maxStdout < prefixCap {
		prefixCap = maxStdout
	}
	stdoutPrefix := NewLimitedBuffer(prefixCap)

	cmd := exec.CommandContext(execCtx, spec.Binary, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = env
	cmd.Stdin = nil
	cmd.Stderr = stderrBuf

	stdoutPipe, pipeErr := cmd.StdoutPipe()
	if pipeErr != nil {
		return CommandResult{}, domain.WrapError(
			domain.ErrInternal,
			fmt.Sprintf("failed to create stdout pipe for %q", binaryBaseName(spec.Binary)),
			"",
			pipeErr,
		)
	}

	afterStart, cleanup, treeErr := setupProcessTree(cmd)
	if treeErr != nil {
		_ = stdoutPipe.Close()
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
		_ = stdoutPipe.Close()
		return r.handleStartError(spec, timeout, timeoutCtx, startTime, err)
	}

	if attachErr := afterStart(cmd); attachErr != nil {
		_ = stdoutPipe.Close()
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

	limitedReader := &limitedStreamReader{
		r:      stdoutPipe,
		limit:  int64(maxStdout),
		prefix: stdoutPrefix,
	}

	abortSubprocess := func() {
		_ = stdoutPipe.Close()
		cancelExec()
		cleanup()
	}

	abortedForConsumeErr := false
	consumeErr := consumeStdout(limitedReader)
	if limitedReader.truncated {
		abortSubprocess()
	} else if consumeErr != nil {
		// Drain briefly so short non-zero exit outputs reach EOF and cmd.Wait()
		// captures the real exit code and stderr.
		n, drainErr := io.Copy(io.Discard, io.LimitReader(limitedReader, streamErrorDrainCap+1))
		if limitedReader.truncated {
			abortSubprocess()
		} else if n > streamErrorDrainCap || drainErr != nil {
			abortedForConsumeErr = true
			abortSubprocess()
		}
	} else {
		// Drain trailing bytes so producers don't hit SIGPIPE on trailing whitespace
		// and post-JSON overflow still trips limitedReader.truncated.
		if _, drainErr := io.Copy(io.Discard, limitedReader); limitedReader.truncated || drainErr != nil {
			abortSubprocess()
		}
	}

	waitErr := cmd.Wait()
	cleanup()

	res := CommandResult{
		Stdout:          stdoutPrefix.TakeBytes(),
		Stderr:          stderrBuf.TakeBytes(),
		Duration:        r.clock.Now().Sub(startTime),
		StdoutTruncated: limitedReader.truncated,
		StderrTruncated: stderrBuf.Truncated(),
	}

	if errors.Is(timeoutCtx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = -1
		return res, domain.WrapError(
			domain.ErrTimeout,
			fmt.Sprintf("command %q timed out after %s", binaryBaseName(spec.Binary), timeout),
			"Check for hung hardware/ports or increase the command timeout if appropriate.",
			timeoutCtx.Err(),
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
	if limitedReader.truncated {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		}
		return res, nil
	}
	if abortedForConsumeErr && consumeErr != nil {
		return res, consumeErr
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
	if consumeErr != nil {
		return res, consumeErr
	}
	return res, nil
}

func normalizeSpecLimits(spec CommandSpec) (timeout time.Duration, maxStdout int, maxStderr int) {
	timeout = spec.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxStdout = spec.MaxStdoutBytes
	if maxStdout <= 0 {
		maxStdout = DefaultMaxStdoutBytes
	}
	maxStderr = spec.MaxStderrBytes
	if maxStderr <= 0 {
		maxStderr = DefaultMaxStderrBytes
	}
	return timeout, maxStdout, maxStderr
}

func (r *OSRunner) handleStartError(spec CommandSpec, timeout time.Duration, timeoutCtx context.Context, startTime time.Time, err error) (CommandResult, error) {
	res := CommandResult{Duration: r.clock.Now().Sub(startTime)}
	if errors.Is(timeoutCtx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = -1
		return res, domain.WrapError(
			domain.ErrTimeout,
			fmt.Sprintf("command %q timed out before start after %s", binaryBaseName(spec.Binary), timeout),
			"Check for hung hardware/ports or increase the command timeout if appropriate.",
			timeoutCtx.Err(),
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

type limitedStreamReader struct {
	r         io.Reader
	limit     int64
	read      int64
	truncated bool
	prefix    *LimitedBuffer
}

func (l *limitedStreamReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	remaining := l.limit - l.read
	if remaining < 0 {
		l.truncated = true
		return 0, errStreamLimitExceeded
	}
	if remaining == 0 {
		// Probe 1 byte past the cap to distinguish exact-limit EOF from overflow.
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			l.truncated = true
			return 0, errStreamLimitExceeded
		}
		return 0, err
	}
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := l.r.Read(p)
	if n > 0 {
		l.read += int64(n)
		if l.prefix != nil {
			_, _ = l.prefix.Write(p[:n])
		}
	}
	return n, err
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

	var candidateComSpec entry
	hasComSpec := false
	for _, kv := range inherited {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := kv[:idx]
		v := kv[idx+1:]
		if strings.EqualFold(k, blockedUnsafeInstallEnv) {
			continue
		}
		nk := normKey(k)
		if isWin && nk == "COMSPEC" {
			candidateComSpec = entry{key: k, val: v}
			hasComSpec = true
			continue
		}
		if _, ok := sharedEnvAllowlist[nk]; ok {
			merged[nk] = entry{key: k, val: v}
			continue
		}
		if _, ok := allowlist[nk]; ok {
			merged[nk] = entry{key: k, val: v}
		}
	}

	if isWin && hasComSpec {
		if isValidWindowsComSpec(candidateComSpec.val, merged["SYSTEMROOT"].val, merged["WINDIR"].val) {
			merged["COMSPEC"] = candidateComSpec
		}
	}

	merged[normKey(updaterNotificationEnv)] = entry{
		key: updaterNotificationEnv,
		val: updaterNotificationValue,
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

func isValidWindowsComSpec(comspec, systemRoot, winDir string) bool {
	cleanCS, ok := cleanWindowsLocalPath(comspec)
	if !ok {
		return false
	}
	for _, base := range []string{systemRoot, winDir} {
		cleanBase, baseOK := cleanWindowsLocalPath(base)
		if !baseOK {
			continue
		}
		want := strings.TrimSuffix(cleanBase, `\`) + `\system32\cmd.exe`
		if cleanCS == want {
			return true
		}
	}
	return false
}

// cleanWindowsLocalPath normalizes a Windows local drive path (e.g., C:\Windows)
// without relying on host OS filepath rules. It rejects UNC paths, relative paths,
// control characters, and any ".." segment.
func cleanWindowsLocalPath(raw string) (string, bool) {
	if len(raw) < 3 || hasControlChar(raw) {
		return "", false
	}
	if strings.HasPrefix(raw, `\\`) || strings.HasPrefix(raw, `//`) {
		return "", false
	}
	p := strings.ReplaceAll(raw, "/", `\`)
	drive := p[0]
	isDrive := (drive >= 'A' && drive <= 'Z') || (drive >= 'a' && drive <= 'z')
	if !isDrive || p[1] != ':' || p[2] != '\\' {
		return "", false
	}
	rest := p[3:]
	var segs []string
	for _, seg := range strings.Split(rest, `\`) {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", false
		}
		segs = append(segs, seg)
	}
	prefix := strings.ToLower(p[:3])
	if len(segs) == 0 {
		return prefix, true
	}
	return prefix + strings.ToLower(strings.Join(segs, `\`)), true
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
