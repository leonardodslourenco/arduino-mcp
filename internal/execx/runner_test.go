package execx_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
)

// TestHelperProcess is invoked as a subprocess by OSRunner tests via os.Args[0].
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_EXECX_HELPER") != "1" {
		return
	}
	args := os.Args
	idx := -1
	for i, a := range args {
		if a == "--" {
			idx = i + 1
			break
		}
	}
	if idx < 0 || idx >= len(args) {
		os.Exit(2)
	}
	mode := args[idx]
	switch mode {
	case "echo":
		fmt.Fprint(os.Stdout, "hello-stdout")
		fmt.Fprint(os.Stderr, "hello-stderr")
		os.Exit(0)
	case "exit":
		code, _ := strconv.Atoi(args[idx+1])
		fmt.Fprint(os.Stdout, "failing-json")
		fmt.Fprint(os.Stderr, "failing-stderr")
		os.Exit(code)
	case "flood":
		chunk := strings.Repeat("A", 1024)
		for i := 0; i < 16; i++ {
			fmt.Fprint(os.Stdout, chunk)
			fmt.Fprint(os.Stderr, chunk)
		}
		os.Exit(0)
	case "sleep":
		time.Sleep(10 * time.Second)
		os.Exit(0)
	case "spawn-grandchild":
		// Spawn a sleeping grandchild inheriting stdout/stderr pipes and print its PID
		// so the test can confirm OS process-tree cleanup terminates grandchildren on timeout.
		grand := exec.Command(os.Args[0], "-test.run=TestHelperProcess", "--", "sleep")
		grand.Env = append(os.Environ(), "GO_WANT_EXECX_HELPER=1")
		grand.Stdout = os.Stdout
		grand.Stderr = os.Stderr
		if err := grand.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "spawn failed: %v", err)
			os.Exit(3)
		}
		fmt.Fprintf(os.Stdout, "GRANDCHILD_PID=%d\n", grand.Process.Pid)
		time.Sleep(10 * time.Second)
		os.Exit(0)
	case "dump-env":
		for _, kv := range os.Environ() {
			fmt.Fprintln(os.Stdout, kv)
		}
		os.Exit(0)
	case "stream-bytes":
		total, _ := strconv.Atoi(args[idx+1])
		chunk := []byte(strings.Repeat("B", 32*1024))
		for remaining := total; remaining > 0; {
			n := len(chunk)
			if n > remaining {
				n = remaining
			}
			if _, err := os.Stdout.Write(chunk[:n]); err != nil {
				os.Exit(1)
			}
			remaining -= n
		}
		os.Exit(0)
	case "stream-exit":
		outLen, _ := strconv.Atoi(args[idx+1])
		errLen, _ := strconv.Atoi(args[idx+2])
		code, _ := strconv.Atoi(args[idx+3])
		if outLen > 0 {
			_, _ = os.Stdout.Write([]byte(strings.Repeat("O", outLen)))
		}
		if errLen > 0 {
			_, _ = os.Stderr.Write([]byte(strings.Repeat("E", errLen)))
		}
		os.Exit(code)
	case "stream-infinite":
		chunk := []byte(strings.Repeat("Z", 64*1024))
		for {
			if _, err := os.Stdout.Write(chunk); err != nil {
				os.Exit(0)
			}
		}
	default:
		os.Exit(99)
	}
}

func helperSpec(mode string, extraArgs ...string) execx.CommandSpec {
	args := []string{"-test.run=TestHelperProcess", "--", mode}
	args = append(args, extraArgs...)
	return execx.CommandSpec{
		Binary: os.Args[0],
		Args:   args,
		EnvOverrides: map[string]string{
			"GO_WANT_EXECX_HELPER": "1",
		},
		Timeout: 10 * time.Second,
	}
}

func TestOSRunner_EchoAndExitCode(t *testing.T) {
	runner := execx.NewOSRunner(nil)

	res, err := runner.Run(context.Background(), helperSpec("echo"))
	if err != nil {
		t.Fatalf("Run(echo) unexpected error: %v", err)
	}
	if res.ExitCode != 0 || string(res.Stdout) != "hello-stdout" || string(res.Stderr) != "hello-stderr" {
		t.Fatalf("unexpected echo result: %+v", res)
	}
	if res.StdoutTruncated || res.StderrTruncated || res.TimedOut {
		t.Fatalf("unexpected flags on echo result: %+v", res)
	}

	resFail, err := runner.Run(context.Background(), helperSpec("exit", "42"))
	if err != nil {
		t.Fatalf("Run(exit 42) expected nil runner error on normal non-zero exit, got %v", err)
	}
	if resFail.ExitCode != 42 {
		t.Fatalf("ExitCode = %d, want 42", resFail.ExitCode)
	}
	if string(resFail.Stdout) != "failing-json" || string(resFail.Stderr) != "failing-stderr" {
		t.Fatalf("unexpected non-zero output: stdout=%q stderr=%q", string(resFail.Stdout), string(resFail.Stderr))
	}
}

func TestOSRunner_Truncation(t *testing.T) {
	runner := execx.NewOSRunner(nil)
	spec := helperSpec("flood")
	spec.MaxStdoutBytes = 512
	spec.MaxStderrBytes = 256

	res, err := runner.Run(context.Background(), spec)
	if err != nil {
		t.Fatalf("Run(flood) unexpected error: %v", err)
	}
	if !res.StdoutTruncated || len(res.Stdout) != 512 {
		t.Fatalf("stdout truncation mismatch: truncated=%v len=%d", res.StdoutTruncated, len(res.Stdout))
	}
	if !res.StderrTruncated || len(res.Stderr) != 256 {
		t.Fatalf("stderr truncation mismatch: truncated=%v len=%d", res.StderrTruncated, len(res.Stderr))
	}
}

func TestOSRunner_TimeoutAndTreeCleanup(t *testing.T) {
	runner := execx.NewOSRunner(nil)
	spec := helperSpec("sleep")
	spec.Timeout = 200 * time.Millisecond

	res, err := runner.Run(context.Background(), spec)
	if !domain.IsCode(err, domain.ErrTimeout) {
		t.Fatalf("Run(sleep) error = %v, want ErrTimeout", err)
	}
	if !res.TimedOut {
		t.Fatalf("expected res.TimedOut == true")
	}

	// Verify grandchild process tree terminates cleanly on timeout and grandchild actually exits (QA-4).
	treeSpec := helperSpec("spawn-grandchild")
	treeSpec.Timeout = 500 * time.Millisecond
	start := time.Now()
	treeRes, treeErr := runner.Run(context.Background(), treeSpec)
	elapsed := time.Since(start)
	if !domain.IsCode(treeErr, domain.ErrTimeout) || !treeRes.TimedOut {
		t.Fatalf("spawn-grandchild timeout mismatch: res=%+v err=%v", treeRes, treeErr)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("spawn-grandchild cleanup took too long (%v); grandchild may have leaked pipes", elapsed)
	}
	grandPID, ok := parseGrandchildPID(string(treeRes.Stdout))
	if !ok {
		t.Fatalf("expected GRANDCHILD_PID in helper stdout, got %q (stderr=%q)", string(treeRes.Stdout), string(treeRes.Stderr))
	}
	if err := waitProcessExited(grandPID, 3*time.Second); err != nil {
		t.Fatalf("grandchild PID %d did not terminate after timeout cleanup: %v", grandPID, err)
	}
}

func parseGrandchildPID(out string) (int, bool) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "GRANDCHILD_PID=") {
			pid, err := strconv.Atoi(strings.TrimPrefix(line, "GRANDCHILD_PID="))
			if err == nil && pid > 0 {
				return pid, true
			}
		}
	}
	return 0, false
}

func TestOSRunner_EnvIsolation(t *testing.T) {
	t.Setenv("ARDUINO_MCP_LEAK_TEST_SECRET", "super-secret-value")

	runner := execx.NewOSRunner(nil)
	spec := helperSpec("dump-env")
	spec.EnvOverrides["EXPLICIT_SAFE_VAR"] = "expected-value"

	res, err := runner.Run(context.Background(), spec)
	if err != nil {
		t.Fatalf("Run(dump-env) failed: %v", err)
	}
	envOut := string(res.Stdout)
	if strings.Contains(envOut, "ARDUINO_MCP_LEAK_TEST_SECRET") || strings.Contains(envOut, "super-secret-value") {
		t.Fatalf("unallowlisted parent env leaked into subprocess: %s", envOut)
	}
	if !strings.Contains(envOut, "EXPLICIT_SAFE_VAR=expected-value") {
		t.Fatalf("expected EnvOverrides entry missing from subprocess env: %s", envOut)
	}
}

func TestOSRunner_ValidationAndNotFound(t *testing.T) {
	runner := execx.NewOSRunner(nil)

	if _, err := runner.Run(context.Background(), execx.CommandSpec{Binary: ""}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("empty binary error = %v, want ErrValidation", err)
	}
	if _, err := runner.Run(context.Background(), execx.CommandSpec{Binary: " arduino-cli "}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("whitespace-padded binary error = %v, want ErrValidation", err)
	}
	for _, shell := range []string{"cmd", "cmd.exe", `C:\Windows\System32\cmd.exe`, "sh", "sh.exe", "/bin/sh", "bash", "bash.exe", "zsh.exe", "powershell.exe", "pwsh", "pwsh.exe", "wscript", "wscript.exe", "cscript", "cscript.exe", "mshta", "mshta.exe", "wsl", "wsl.exe"} {
		if _, err := runner.Run(context.Background(), execx.CommandSpec{Binary: shell, Args: []string{"/c", "echo"}}); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("shell binary %q error = %v, want ErrValidation", shell, err)
		}
	}
	if _, err := runner.Run(context.Background(), execx.CommandSpec{
		Binary: os.Args[0],
		Args:   []string{"bad\x00arg"},
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("NUL arg error = %v, want ErrValidation", err)
	}
	if _, err := runner.Run(context.Background(), execx.CommandSpec{
		Binary:       os.Args[0],
		EnvOverrides: map[string]string{"BAD=KEY": "1"},
	}); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("invalid env key error = %v, want ErrValidation", err)
	}

	if _, err := runner.Run(context.Background(), execx.CommandSpec{
		Binary: "definitely-missing-arduino-mcp-binary-99999",
	}); !domain.IsCode(err, domain.ErrCLINotFound) {
		t.Fatalf("missing binary error = %v, want ErrCLINotFound", err)
	}
}

func TestValidateBinarySafety(t *testing.T) {
	if err := execx.ValidateBinarySafety("arduino-cli"); err != nil {
		t.Fatalf("expected arduino-cli to be allowed, got %v", err)
	}
	if err := execx.ValidateBinarySafety("/usr/local/bin/arduino-cli"); err != nil {
		t.Fatalf("expected full binary path to be allowed, got %v", err)
	}
	for _, bad := range []string{
		"",
		"   ",
		" arduino-cli ",
		"arduino-cli\n",
		"cmd.exe",
		`C:\Windows\System32\cmd.exe`,
		"/bin/sh",
		"powershell.exe",
		"pwsh",
		"wscript.exe",
	} {
		if err := execx.ValidateBinarySafety(bad); !domain.IsCode(err, domain.ErrValidation) {
			t.Errorf("ValidateBinarySafety(%q) = %v, want ErrValidation", bad, err)
		}
	}
}

func TestOSRunner_PreStartDeadlineTimeout(t *testing.T) {
	runner := execx.NewOSRunner(nil)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	spec := helperSpec("echo")
	res, err := runner.Run(ctx, spec)
	if !domain.IsCode(err, domain.ErrTimeout) {
		t.Fatalf("expired deadline before Start error = %v, want ErrTimeout", err)
	}
	if !res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("expected TimedOut=true ExitCode=-1, got %+v", res)
	}
}

func TestOSRunner_RunStream(t *testing.T) {
	runner := execx.NewOSRunner(nil)
	var _ execx.StreamingCommandRunner = runner

	t.Run("streams >10 MiB stdout cleanly", func(t *testing.T) {
		const wantBytes = 12 * 1024 * 1024
		spec := helperSpec("stream-bytes", strconv.Itoa(wantBytes))
		spec.MaxStdoutBytes = 16 * 1024 * 1024

		var got int64
		res, err := runner.RunStream(context.Background(), spec, func(r io.Reader) error {
			n, copyErr := io.Copy(io.Discard, r)
			got = n
			return copyErr
		})
		if err != nil {
			t.Fatalf("RunStream(>10 MiB) error = %v", err)
		}
		if got != wantBytes {
			t.Fatalf("streamed %d bytes, want %d", got, wantBytes)
		}
		if res.ExitCode != 0 || res.StdoutTruncated || res.TimedOut {
			t.Fatalf("unexpected result flags: exit=%d stdoutTrunc=%v timedOut=%v", res.ExitCode, res.StdoutTruncated, res.TimedOut)
		}
		if len(res.Stdout) != 64*1024 {
			t.Fatalf("stdout prefix len = %d, want 64 KiB cap", len(res.Stdout))
		}
	})

	t.Run("exceeding MaxStdoutBytes truncates without deadlock", func(t *testing.T) {
		spec := helperSpec("stream-infinite")
		spec.MaxStdoutBytes = 128 * 1024
		spec.Timeout = 5 * time.Second

		start := time.Now()
		var got int64
		res, err := runner.RunStream(context.Background(), spec, func(r io.Reader) error {
			n, copyErr := io.Copy(io.Discard, r)
			got = n
			return copyErr
		})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("RunStream(overflow) unexpected error = %v", err)
		}
		if !res.StdoutTruncated {
			t.Fatalf("expected StdoutTruncated=true, got %+v", res)
		}
		if got != int64(spec.MaxStdoutBytes) {
			t.Fatalf("consumer read %d bytes, want exact cap %d", got, spec.MaxStdoutBytes)
		}
		if len(res.Stdout) != 64*1024 {
			t.Fatalf("stdout prefix len = %d, want 64 KiB", len(res.Stdout))
		}
		if elapsed > 3*time.Second {
			t.Fatalf("RunStream(overflow) took too long (%v); possible deadlock", elapsed)
		}
	})

	t.Run("early consumer error on large producer cancels without deadlock", func(t *testing.T) {
		sentinel := errors.New("early parse failure")
		spec := helperSpec("stream-infinite")
		spec.MaxStdoutBytes = 64 * 1024 * 1024
		spec.Timeout = 5 * time.Second

		start := time.Now()
		res, err := runner.RunStream(context.Background(), spec, func(r io.Reader) error {
			var buf [128]byte
			_, _ = io.ReadFull(r, buf[:])
			return sentinel
		})
		elapsed := time.Since(start)
		if !errors.Is(err, sentinel) {
			t.Fatalf("RunStream(early error) err = %v, want %v", err, sentinel)
		}
		if res.TimedOut || res.StdoutTruncated {
			t.Fatalf("unexpected flags on early consumer abort: timedOut=%v trunc=%v", res.TimedOut, res.StdoutTruncated)
		}
		if elapsed > 3*time.Second {
			t.Fatalf("RunStream(early error) took too long (%v); possible deadlock", elapsed)
		}
	})

	t.Run("non-zero exit preserves ExitCode and bounded prefix even when consumer errors", func(t *testing.T) {
		spec := helperSpec("stream-exit", "1024", "4096", "23")
		spec.MaxStdoutBytes = 1024 * 1024
		spec.MaxStderrBytes = 256

		res, err := runner.RunStream(context.Background(), spec, func(io.Reader) error {
			return errors.New("json parse error on non-zero exit")
		})
		if err != nil {
			t.Fatalf("RunStream(non-zero exit) expected nil runner error, got %v", err)
		}
		if res.ExitCode != 23 {
			t.Fatalf("ExitCode = %d, want 23", res.ExitCode)
		}
		if len(res.Stdout) != 1024 {
			t.Fatalf("stdout prefix len = %d, want 1024", len(res.Stdout))
		}
		if len(res.Stderr) != 256 || !res.StderrTruncated {
			t.Fatalf("stderr bounding mismatch: len=%d truncated=%v", len(res.Stderr), res.StderrTruncated)
		}
	})

	t.Run("timeout returns ErrTimeout", func(t *testing.T) {
		spec := helperSpec("sleep")
		spec.Timeout = 200 * time.Millisecond

		res, err := runner.RunStream(context.Background(), spec, func(r io.Reader) error {
			_, copyErr := io.Copy(io.Discard, r)
			return copyErr
		})
		if !domain.IsCode(err, domain.ErrTimeout) {
			t.Fatalf("RunStream(sleep) error = %v, want ErrTimeout", err)
		}
		if !res.TimedOut || res.ExitCode != -1 {
			t.Fatalf("expected TimedOut=true ExitCode=-1, got %+v", res)
		}
	})

	t.Run("nil consumer returns ErrValidation", func(t *testing.T) {
		if _, err := runner.RunStream(context.Background(), helperSpec("echo"), nil); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("RunStream(nil) error = %v, want ErrValidation", err)
		}
	})
}
