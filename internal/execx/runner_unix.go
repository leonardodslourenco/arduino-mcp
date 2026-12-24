//go:build !windows

package execx

import (
	"os/exec"
	"sync"
	"syscall"
	"time"
)

func validateBinaryTarget(string) error {
	return nil
}

func setupProcessTree(cmd *exec.Cmd) (afterStart func(*exec.Cmd) error, cleanup func(), err error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second

	var (
		mu       sync.Mutex
		pgid     int
		canceled bool
	)

	cmd.Cancel = func() error {
		mu.Lock()
		canceled = true
		p := pgid
		pgid = 0
		mu.Unlock()

		if p == 0 && cmd.Process != nil {
			p = cmd.Process.Pid
		}
		if p > 0 {
			return syscall.Kill(-p, syscall.SIGKILL)
		}
		return nil
	}

	afterStart = func(started *exec.Cmd) error {
		mu.Lock()
		defer mu.Unlock()
		if started.Process == nil {
			return nil
		}
		if canceled {
			_ = syscall.Kill(-started.Process.Pid, syscall.SIGKILL)
			return nil
		}
		pgid = started.Process.Pid
		return nil
	}

	cleanup = func() {
		mu.Lock()
		p := pgid
		pgid = 0
		mu.Unlock()
		if p > 0 {
			_ = syscall.Kill(-p, syscall.SIGKILL)
		}
	}

	return afterStart, cleanup, nil
}
