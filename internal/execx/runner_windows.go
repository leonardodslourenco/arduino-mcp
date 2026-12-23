//go:build windows

package execx

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW     = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObj = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJob   = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject   = kernel32.NewProc("TerminateJobObject")
)

const (
	jobObjectExtendedLimitInformationClass = 9
	jobObjectLimitKillOnJobClose           = 0x00002000
	processSetQuota                        = 0x0100
	processTerminate                       = 0x0001
	processQueryLimitedInfo                = 0x1000
	stillActiveExitCode                    = 259
	errInvalidParameter                    = syscall.Errno(87)
)

var disallowedScriptExtensions = map[string]struct{}{
	".bat": {},
	".cmd": {},
	".ps1": {},
	".vbs": {},
	".vbe": {},
	".js":  {},
	".jse": {},
	".wsf": {},
	".wsh": {},
	".hta": {},
	".scr": {},
}

func validateBinaryTarget(binary string) error {
	if err := checkScriptExtension(binary); err != nil {
		return err
	}
	if filepath.Ext(binary) == "" || !strings.ContainsAny(binary, `/\`) {
		resolved, _ := exec.LookPath(binary)
		if resolved != "" {
			if extErr := checkScriptExtension(resolved); extErr != nil {
				return extErr
			}
		}
	}
	return nil
}

func checkScriptExtension(target string) error {
	ext := strings.ToLower(filepath.Ext(target))
	if _, forbidden := disallowedScriptExtensions[ext]; forbidden {
		return domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("script/batch execution via %q (%s) is forbidden", binaryBaseName(target), ext),
			"Invoke the compiled native executable directly without a batch or script shim.",
		)
	}
	return nil
}

func createKillOnCloseJob() (syscall.Handle, error) {
	r1, _, err := procCreateJobObjectW.Call(0, 0)
	if r1 == 0 {
		return 0, err
	}
	handle := syscall.Handle(r1)

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose

	r2, _, setErr := procSetInformationJobObj.Call(
		uintptr(handle),
		uintptr(jobObjectExtendedLimitInformationClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r2 == 0 {
		_ = syscall.CloseHandle(handle)
		return 0, setErr
	}
	return handle, nil
}

func assignPIDToJob(job syscall.Handle, pid int) error {
	hProc, err := syscall.OpenProcess(processSetQuota|processTerminate|processQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		// Short-lived child already exited and was reaped before OpenProcess.
		if errors.Is(err, errInvalidParameter) {
			return nil
		}
		return fmt.Errorf("OpenProcess(pid=%d): %w", pid, err)
	}
	defer syscall.CloseHandle(hProc)

	r1, _, assignErr := procAssignProcessToJob.Call(uintptr(job), uintptr(hProc))
	if r1 == 0 {
		// If the child exited right between OpenProcess and AssignProcessToJobObject,
		// Windows returns ERROR_ACCESS_DENIED; confirm exit status before treating as failure.
		var exitCode uint32
		if codeErr := syscall.GetExitCodeProcess(hProc, &exitCode); codeErr == nil && exitCode != stillActiveExitCode {
			return nil
		}
		return fmt.Errorf("AssignProcessToJobObject(pid=%d): %w", pid, assignErr)
	}
	return nil
}

func terminateJob(job syscall.Handle, exitCode uint32) {
	_, _, _ = procTerminateJobObject.Call(uintptr(job), uintptr(exitCode))
}

func setupProcessTree(cmd *exec.Cmd) (afterStart func(*exec.Cmd) error, cleanup func(), err error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.WaitDelay = 2 * time.Second

	jobHandle, err := createKillOnCloseJob()
	if err != nil {
		return nil, nil, fmt.Errorf("create Windows Job Object: %w", err)
	}

	var (
		mu       sync.Mutex
		canceled bool
		closed   bool
	)

	closeJobLocked := func(terminate bool) {
		if closed {
			return
		}
		closed = true
		if jobHandle != 0 {
			if terminate {
				terminateJob(jobHandle, 1)
			}
			_ = syscall.CloseHandle(jobHandle)
			jobHandle = 0
		}
	}

	cmd.Cancel = func() error {
		mu.Lock()
		canceled = true
		closeJobLocked(true)
		mu.Unlock()
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}

	afterStart = func(started *exec.Cmd) error {
		mu.Lock()
		defer mu.Unlock()
		if started.Process == nil {
			return nil
		}
		if canceled || closed {
			_ = started.Process.Kill()
			return nil
		}
		if jobHandle != 0 {
			return assignPIDToJob(jobHandle, started.Process.Pid)
		}
		return nil
	}

	cleanup = func() {
		mu.Lock()
		defer mu.Unlock()
		closeJobLocked(false)
	}

	return afterStart, cleanup, nil
}
