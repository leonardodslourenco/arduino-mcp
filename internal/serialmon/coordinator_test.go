package serialmon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

func testPort(n int) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("COM%d", n)
	}
	return fmt.Sprintf("/dev/ttyUSB%d", n)
}

func testPortVariant(n int) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf(`\\.\com%d`, n)
	}
	return fmt.Sprintf("/dev/ttyUSB%d", n)
}

func TestCoordinator_MonitorLifecycleAndBusyState(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	clk := newFakeClock(t0)
	opener := newFakeSerialOpener()
	port1 := newFakeSerialPort()
	opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
		return port1, nil
	}

	coord := NewPortCoordinator(opener, WithClock(clk))
	ctx := context.Background()
	p := testPort(5)

	// Start monitoring.
	st, err := coord.StartMonitor(ctx, StartRequest{Port: p, BaudRate: 115200})
	if err != nil {
		t.Fatalf("StartMonitor failed: %v", err)
	}
	if st.State != domain.PortStateMonitoring {
		t.Fatalf("expected monitoring state, got %s", st.State)
	}

	// Duplicate StartMonitor on already-monitoring port must fast-fail with ErrPortBusyInState.
	_, err = coord.StartMonitor(ctx, StartRequest{Port: p, BaudRate: 115200})
	if !domain.IsCode(err, domain.ErrPortBusyInState) {
		t.Fatalf("expected ErrPortBusyInState on duplicate StartMonitor, got %v", err)
	}

	// Push data including partial line and verify read + idle flush.
	port1.Push([]byte("boot ok\npartial"))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if coord.Status(p).Buffer.TotalBytes >= uint64(len("boot ok\npartial")) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	res, err := coord.ReadMonitor(context.Background(), ReadRequest{Port: p, Since: 0, Limit: 10})
	if err != nil {
		t.Fatalf("ReadMonitor failed: %v", err)
	}
	if len(res.Entries) != 1 || res.Entries[0].Text != "boot ok" {
		t.Fatalf("expected 'boot ok', got %+v", res.Entries)
	}

	clk.Advance(DefaultIdleFlush)
	res2, err := coord.ReadMonitor(context.Background(), ReadRequest{Port: p, Since: res.NextCursor, Limit: 10})
	if err != nil {
		t.Fatalf("ReadMonitor after idle flush failed: %v", err)
	}
	if len(res2.Entries) != 1 || res2.Entries[0].Text != "partial" || !res2.Entries[0].Partial {
		t.Fatalf("expected flushed partial line, got %+v", res2.Entries)
	}

	// StopMonitor closes port and transitions to closed; repeating is idempotent.
	st, err = coord.StopMonitor(ctx, p)
	if err != nil {
		t.Fatalf("StopMonitor failed: %v", err)
	}
	if st.State != domain.PortStateClosed {
		t.Fatalf("expected closed state, got %s", st.State)
	}
	st, err = coord.StopMonitor(ctx, p)
	if err != nil || st.State != domain.PortStateClosed {
		t.Fatalf("expected idempotent StopMonitor, got st=%+v err=%v", st, err)
	}
	if opener.OpenCount() != 1 {
		t.Fatalf("expected exactly 1 open, got %d", opener.OpenCount())
	}
}

func TestCoordinator_UploadLockNoProbeAndNonBlockingCallback(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	clk := newFakeClock(t0)
	opener := newFakeSerialOpener()

	var opened atomic.Int32
	opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
		opened.Add(1)
		return newFakeSerialPort(), nil
	}

	coord := NewPortCoordinator(
		opener,
		WithClock(clk),
		WithReleaseGrace(300*time.Millisecond),
		WithPostResetSettle(300*time.Millisecond),
	)
	p := testPort(5)

	if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
		t.Fatalf("StartMonitor failed: %v", err)
	}
	if opened.Load() != 1 {
		t.Fatalf("expected 1 open before upload, got %d", opened.Load())
	}

	done := make(chan struct {
		res UploadLockResult
		err error
	}, 1)

	inUpload := make(chan struct{})
	releaseUpload := make(chan struct{})

	go func() {
		res, err := coord.WithUploadLock(context.Background(), UploadLockRequest{
			Port:          p,
			ResumeMonitor: true,
		}, func(ctx context.Context) (UploadOutcome, error) {
			// Verify ZERO open/close probe occurred during releasing.
			if opened.Load() != 1 {
				return UploadOutcome{}, fmt.Errorf("unexpected extra open probe: %d", opened.Load())
			}
			// Verify Status, ReadMonitor, and Diagnose do NOT deadlock inside callback.
			st := coord.Status(p)
			if st.State != domain.PortStateUploading {
				return UploadOutcome{}, fmt.Errorf("expected uploading state, got %s", st.State)
			}
			if _, err := coord.ReadMonitor(context.Background(), ReadRequest{Port: p}); err != nil {
				return UploadOutcome{}, err
			}
			_ = coord.Diagnose(p)

			// Verify concurrent mutating calls fast-fail with ErrPortBusyInState.
			if _, err := coord.StartMonitor(ctx, StartRequest{Port: p, BaudRate: 115200}); !domain.IsCode(err, domain.ErrPortBusyInState) {
				return UploadOutcome{}, fmt.Errorf("expected ErrPortBusyInState on StartMonitor during upload, got %v", err)
			}
			if _, err := coord.StopMonitor(ctx, p); !domain.IsCode(err, domain.ErrPortBusyInState) {
				return UploadOutcome{}, fmt.Errorf("expected ErrPortBusyInState on StopMonitor during upload, got %v", err)
			}
			if _, err := coord.WithUploadLock(ctx, UploadLockRequest{Port: p}, func(context.Context) (UploadOutcome, error) {
				return UploadOutcome{}, nil
			}); !domain.IsCode(err, domain.ErrPortBusyInState) {
				return UploadOutcome{}, fmt.Errorf("expected ErrPortBusyInState on nested WithUploadLock, got %v", err)
			}

			close(inUpload)
			<-releaseUpload
			return UploadOutcome{}, nil
		})
		done <- struct {
			res UploadLockResult
			err error
		}{res, err}
	}()

	// Wait for release grace timer (300ms) and advance clock.
	if !clk.WaitForWaiters(1, 2*time.Second) {
		t.Fatalf("expected coordinator to wait on releaseGrace timer")
	}
	// While releasing, concurrent StartMonitor must fast-fail.
	if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); !domain.IsCode(err, domain.ErrPortBusyInState) {
		t.Fatalf("expected ErrPortBusyInState during releasing, got %v", err)
	}
	clk.Advance(300 * time.Millisecond)

	<-inUpload
	close(releaseUpload)

	// Wait for post-reset settle timer (300ms) and advance clock.
	if !clk.WaitForWaiters(1, 2*time.Second) {
		t.Fatalf("expected coordinator to wait on postResetSettle timer")
	}
	clk.Advance(300 * time.Millisecond)

	out := <-done
	if out.err != nil {
		t.Fatalf("WithUploadLock failed: %v", out.err)
	}
	if !out.res.WasMonitoring || !out.res.Resumed || out.res.FinalState != domain.PortStateMonitoring {
		t.Fatalf("unexpected upload lock result: %+v", out.res)
	}
	if opened.Load() != 2 {
		t.Fatalf("expected exactly 2 opens (initial + resume), got %d", opened.Load())
	}
	_ = coord.CloseAll(context.Background())
}

func TestCoordinator_MidReleaseCancellation(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	opener := newFakeSerialOpener()
	coord := NewPortCoordinator(opener, WithClock(clk), WithReleaseGrace(300*time.Millisecond))
	p := testPort(5)

	if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
		t.Fatalf("StartMonitor failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	fnCalled := atomic.Bool{}

	go func() {
		_, err := coord.WithUploadLock(ctx, UploadLockRequest{Port: p, ResumeMonitor: true}, func(context.Context) (UploadOutcome, error) {
			fnCalled.Store(true)
			return UploadOutcome{}, nil
		})
		errCh <- err
	}()

	if !clk.WaitForWaiters(1, 2*time.Second) {
		t.Fatalf("expected coordinator to block in releaseGrace")
	}
	cancel()

	err := <-errCh
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if fnCalled.Load() {
		t.Fatalf("upload callback must not run after mid-release cancellation")
	}
	if st := coord.Status(p); st.State != domain.PortStateClosed {
		t.Fatalf("port must not stay stuck in releasing; got %s", st.State)
	}
}

func TestCoordinator_UploadFailureAndClosedUpload(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	opener := newFakeSerialOpener()
	coord := NewPortCoordinator(opener, WithClock(clk))
	p := testPort(5)

	// closed -> uploading -> closed (success)
	res, err := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: p, ResumeMonitor: true}, func(context.Context) (UploadOutcome, error) {
		return UploadOutcome{}, nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.WasMonitoring || res.Resumed || res.FinalState != domain.PortStateClosed {
		t.Fatalf("unexpected closed-upload result: %+v", res)
	}

	// monitoring -> releasing -> uploading -> failed -> closed
	if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
		t.Fatalf("StartMonitor failed: %v", err)
	}
	sentinel := errors.New("flash checksum failed")
	errCh := make(chan error, 1)
	go func() {
		_, e := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: p, ResumeMonitor: true}, func(context.Context) (UploadOutcome, error) {
			return UploadOutcome{}, sentinel
		})
		errCh <- e
	}()
	if !clk.WaitForWaiters(1, 2*time.Second) {
		t.Fatalf("expected releaseGrace wait")
	}
	clk.Advance(time.Second)

	gotErr := <-errCh
	if !errors.Is(gotErr, sentinel) {
		t.Fatalf("expected exact sentinel error, got %v", gotErr)
	}
	if st := coord.Status(p); st.State != domain.PortStateClosed {
		t.Fatalf("expected port closed after failed upload, got %s", st.State)
	}
	if opener.OpenCount() != 1 {
		t.Fatalf("must not reopen after failed upload; got %d opens", opener.OpenCount())
	}
}

func TestCoordinator_ResumeBackoffAndWarning(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	opener := newFakeSerialOpener()
	var attempts atomic.Int32
	opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
		n := attempts.Add(1)
		if n == 1 {
			return newFakeSerialPort(), nil // initial monitor
		}
		if n <= 3 {
			return nil, errors.New("FileNotFoundError(2, 'The system cannot find the file specified.', None, 2)")
		}
		return newFakeSerialPort(), nil // succeeds on 3rd resume attempt (after 250ms, 500ms)
	}

	coord := NewPortCoordinator(
		opener,
		WithClock(clk),
		WithReleaseGrace(300*time.Millisecond),
		WithPostResetSettle(300*time.Millisecond),
		WithResumeBackoff([]time.Duration{250 * time.Millisecond, 500 * time.Millisecond, 1000 * time.Millisecond}),
	)
	p := testPort(5)
	if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
		t.Fatalf("StartMonitor failed: %v", err)
	}

	done := make(chan UploadLockResult, 1)
	go func() {
		res, err := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: p, ResumeMonitor: true}, func(context.Context) (UploadOutcome, error) {
			return UploadOutcome{}, nil
		})
		if err != nil {
			t.Errorf("unexpected upload error: %v", err)
		}
		done <- res
	}()

	// Release grace + post-reset settle + 250ms backoff + 500ms backoff.
	for _, d := range []time.Duration{300 * time.Millisecond, 300 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond} {
		if !clk.WaitForWaiters(1, 2*time.Second) {
			t.Fatalf("expected waiter before advancing %s", d)
		}
		clk.Advance(d)
	}

	res := <-done
	if !res.Resumed || res.FinalState != domain.PortStateMonitoring || res.ResumeWarning != "" {
		t.Fatalf("expected resume success on retry, got %+v", res)
	}
	if attempts.Load() != 4 {
		t.Fatalf("expected 4 total open calls (1 initial + 3 resume attempts), got %d", attempts.Load())
	}
	_ = coord.CloseAll(context.Background())

	// Exhaust all retries -> non-fatal ResumeWarning.
	attempts.Store(0)
	opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
		if attempts.Add(1) == 1 {
			return newFakeSerialPort(), nil
		}
		return nil, errors.New("port busy")
	}
	coord2 := NewPortCoordinator(
		opener,
		WithClock(clk),
		WithReleaseGrace(50*time.Millisecond),
		WithPostResetSettle(50*time.Millisecond),
		WithResumeBackoff([]time.Duration{100 * time.Millisecond, 200 * time.Millisecond}),
	)
	if _, err := coord2.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
		t.Fatalf("StartMonitor failed: %v", err)
	}
	done2 := make(chan struct {
		res UploadLockResult
		err error
	}, 1)
	go func() {
		r, e := coord2.WithUploadLock(context.Background(), UploadLockRequest{Port: p, ResumeMonitor: true}, func(context.Context) (UploadOutcome, error) {
			return UploadOutcome{}, nil
		})
		done2 <- struct {
			res UploadLockResult
			err error
		}{r, e}
	}()
	for _, d := range []time.Duration{50 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond} {
		if !clk.WaitForWaiters(1, 2*time.Second) {
			t.Fatalf("expected waiter before advancing %s", d)
		}
		clk.Advance(d)
	}
	out2 := <-done2
	if out2.err != nil {
		t.Fatalf("expected upload success preserved when reopen fails, got %v", out2.err)
	}
	if out2.res.Resumed || out2.res.FinalState != domain.PortStateClosed || out2.res.ResumeWarning == "" {
		t.Fatalf("expected non-fatal ResumeWarning and closed state, got %+v", out2.res)
	}
}

func TestCoordinator_USBCDCPortMigration(t *testing.T) {
	t.Run("migrates to new port key and preserves buffer", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		opener := newFakeSerialOpener()
		pOld := newFakeSerialPort()
		pNew := newFakeSerialPort()
		portOld := testPort(5)
		portNew := testPort(6)
		opener.onOpen = func(_ context.Context, cfg OpenConfig) (SerialPort, error) {
			if cfg.Port == portNew {
				return pNew, nil
			}
			return pOld, nil
		}

		coord := NewPortCoordinator(opener, WithClock(clk), WithReleaseGrace(10*time.Millisecond), WithPostResetSettle(10*time.Millisecond))
		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: portOld, BaudRate: 115200}); err != nil {
			t.Fatalf("StartMonitor failed: %v", err)
		}
		pOld.Push([]byte("pre-upload line\n"))
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && coord.Status(portOld).Buffer.TotalEntries == 0 {
			time.Sleep(5 * time.Millisecond)
		}

		done := make(chan UploadLockResult, 1)
		go func() {
			res, err := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: portOld, ResumeMonitor: true}, func(context.Context) (UploadOutcome, error) {
				return UploadOutcome{UpdatedUploadPort: portNew}, nil
			})
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			done <- res
		}()
		for i := 0; i < 2; i++ {
			if !clk.WaitForWaiters(1, 2*time.Second) {
				t.Fatalf("expected timer waiter %d", i)
			}
			clk.Advance(10 * time.Millisecond)
		}
		res := <-done
		if !res.Resumed || res.FinalState != domain.PortStateMonitoring || res.ResumedPort != portNew {
			t.Fatalf("expected migrated resume on %s, got %+v", portNew, res)
		}
		if coord.Status(portOld).State != domain.PortStateClosed {
			t.Fatalf("expected old port closed after migration")
		}
		if coord.Status(portNew).State != domain.PortStateMonitoring {
			t.Fatalf("expected new port monitoring after migration")
		}
		bufRes, err := coord.ReadMonitor(context.Background(), ReadRequest{Port: portNew})
		if err != nil || len(bufRes.Entries) != 1 || bufRes.Entries[0].Text != "pre-upload line" {
			t.Fatalf("expected buffer preserved on migrated port, got %+v err=%v", bufRes, err)
		}
		_ = coord.CloseAll(context.Background())
	})

	t.Run("replaces existing closed target key", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		opener := newFakeSerialOpener()
		coord := NewPortCoordinator(opener, WithClock(clk), WithReleaseGrace(10*time.Millisecond), WithPostResetSettle(10*time.Millisecond))
		portOld := testPort(5)
		portNew := testPort(6)

		// Create closed target session.
		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: portNew, BaudRate: 9600}); err != nil {
			t.Fatalf("StartMonitor new failed: %v", err)
		}
		if _, err := coord.StopMonitor(context.Background(), portNew); err != nil {
			t.Fatalf("StopMonitor new failed: %v", err)
		}
		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: portOld, BaudRate: 115200}); err != nil {
			t.Fatalf("StartMonitor old failed: %v", err)
		}

		done := make(chan UploadLockResult, 1)
		go func() {
			res, err := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: portOld, ResumeMonitor: true}, func(context.Context) (UploadOutcome, error) {
				return UploadOutcome{UpdatedUploadPort: portNew}, nil
			})
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			done <- res
		}()
		for i := 0; i < 2; i++ {
			clk.WaitForWaiters(1, 2*time.Second)
			clk.Advance(10 * time.Millisecond)
		}
		res := <-done
		if !res.Resumed || coord.Status(portNew).State != domain.PortStateMonitoring {
			t.Fatalf("expected closed target replaced and resumed, got %+v", res)
		}
		_ = coord.CloseAll(context.Background())
	})

	t.Run("does not clobber busy target key", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		opener := newFakeSerialOpener()
		coord := NewPortCoordinator(opener, WithClock(clk), WithReleaseGrace(10*time.Millisecond), WithPostResetSettle(10*time.Millisecond))
		portOld := testPort(5)
		portBusy := testPort(6)

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: portOld, BaudRate: 115200}); err != nil {
			t.Fatalf("StartMonitor old failed: %v", err)
		}
		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: portBusy, BaudRate: 9600}); err != nil {
			t.Fatalf("StartMonitor busy failed: %v", err)
		}

		done := make(chan UploadLockResult, 1)
		go func() {
			res, err := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: portOld, ResumeMonitor: true}, func(context.Context) (UploadOutcome, error) {
				return UploadOutcome{UpdatedUploadPort: portBusy}, nil
			})
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			done <- res
		}()
		for i := 0; i < 2; i++ {
			clk.WaitForWaiters(1, 2*time.Second)
			clk.Advance(10 * time.Millisecond)
		}
		res := <-done
		if res.Resumed || res.ResumeWarning == "" || !strings.Contains(strings.ToLower(res.ResumeWarning), "busy") {
			t.Fatalf("expected non-fatal busy ResumeWarning, got %+v", res)
		}
		if coord.Status(portBusy).State != domain.PortStateMonitoring || coord.Status(portBusy).BaudRate != 9600 {
			t.Fatalf("busy target port must not be clobbered: %+v", coord.Status(portBusy))
		}
		if coord.Status(portOld).State != domain.PortStateClosed {
			t.Fatalf("source port should be closed after blocked migration")
		}
		_ = coord.CloseAll(context.Background())
	})

	t.Run("normalized same key causes no self-conflict", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		opener := newFakeSerialOpener()
		coord := NewPortCoordinator(opener, WithClock(clk), WithReleaseGrace(10*time.Millisecond), WithPostResetSettle(10*time.Millisecond))
		p := testPort(5)
		pVar := testPortVariant(5)

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatalf("StartMonitor failed: %v", err)
		}
		done := make(chan UploadLockResult, 1)
		go func() {
			res, err := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: p, ResumeMonitor: true}, func(context.Context) (UploadOutcome, error) {
				return UploadOutcome{UpdatedUploadPort: pVar}, nil
			})
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			done <- res
		}()
		for i := 0; i < 2; i++ {
			clk.WaitForWaiters(1, 2*time.Second)
			clk.Advance(10 * time.Millisecond)
		}
		res := <-done
		if !res.Resumed || res.ResumeWarning != "" || res.FinalState != domain.PortStateMonitoring {
			t.Fatalf("expected no self-conflict on normalized same port key, got %+v", res)
		}
		_ = coord.CloseAll(context.Background())
	})
}

func TestCoordinator_CloseAllAndShutdownGuard(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	opener := newFakeSerialOpener()
	ports := []*fakeSerialPort{newFakeSerialPort(), newFakeSerialPort()}
	var idx atomic.Int32
	opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
		i := int(idx.Add(1) - 1)
		return ports[i%len(ports)], nil
	}

	coord := NewPortCoordinator(opener, WithClock(clk))
	p1, p2 := testPort(5), testPort(6)
	if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p1, BaudRate: 115200}); err != nil {
		t.Fatalf("StartMonitor p1 failed: %v", err)
	}
	if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p2, BaudRate: 115200}); err != nil {
		t.Fatalf("StartMonitor p2 failed: %v", err)
	}

	if err := coord.CloseAll(context.Background()); err != nil {
		t.Fatalf("CloseAll failed: %v", err)
	}
	if coord.Status(p1).State != domain.PortStateClosed || coord.Status(p2).State != domain.PortStateClosed {
		t.Fatalf("expected all ports closed after CloseAll")
	}
	if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p1, BaudRate: 115200}); !domain.IsCode(err, domain.ErrPortBusyInState) {
		t.Fatalf("expected shutdown guard ErrPortBusyInState, got %v", err)
	}
	if _, err := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: p1}, func(context.Context) (UploadOutcome, error) {
		return UploadOutcome{}, nil
	}); !domain.IsCode(err, domain.ErrPortBusyInState) {
		t.Fatalf("expected shutdown guard ErrPortBusyInState on WithUploadLock, got %v", err)
	}

	// Timeout reporting when a reader refuses to unblock.
	stuckPort := newFakeSerialPort()
	stuckPort.stuckRead = true
	opener2 := newFakeSerialOpener()
	opener2.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
		return stuckPort, nil
	}
	coord2 := NewPortCoordinator(opener2, WithClock(clk), WithReaderWaitTimeout(50*time.Millisecond))
	if _, err := coord2.StartMonitor(context.Background(), StartRequest{Port: p1, BaudRate: 115200}); err != nil {
		t.Fatalf("StartMonitor stuck port failed: %v", err)
	}
	select {
	case <-stuckPort.readEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for reader goroutine to enter Read")
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	err := coord2.CloseAll(closeCtx)
	if err == nil {
		t.Fatalf("expected CloseAll timeout error for stuck reader")
	}
	// Clean up goroutine so no leak remains.
	stuckPort.Unblock()
}

func TestCoordinator_ConcurrentListStatesAndStatus(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	opener := newFakeSerialOpener()
	coord := NewPortCoordinator(opener, WithClock(clk))
	p := testPort(5)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_, _ = coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200})
			_, _ = coord.StopMonitor(context.Background(), p)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_ = coord.ListStates()
			_ = coord.Status(p)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _ = coord.ReadMonitor(context.Background(), ReadRequest{Port: p})
			_ = coord.Diagnose(p)
		}
	}()
	wg.Wait()
	_ = coord.CloseAll(context.Background())
}

func TestCoordinator_WithUploadLock_PanicRecovery(t *testing.T) {
	t.Run("panic in upload callback propagates and resets port to closed", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		opener := newFakeSerialOpener()
		coord := NewPortCoordinator(opener, WithClock(clk), WithReleaseGrace(10*time.Millisecond))
		p := testPort(5)

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatalf("StartMonitor failed: %v", err)
		}

		panicCh := make(chan any, 1)
		go func() {
			defer func() {
				panicCh <- recover()
			}()
			_, _ = coord.WithUploadLock(context.Background(), UploadLockRequest{
				Port:          p,
				ResumeMonitor: true,
			}, func(context.Context) (UploadOutcome, error) {
				panic("simulated upload panic")
			})
		}()

		if !clk.WaitForWaiters(1, 2*time.Second) {
			t.Fatalf("expected coordinator to wait on releaseGrace timer")
		}
		clk.Advance(10 * time.Millisecond)

		gotPanic := <-panicCh
		if gotPanic != "simulated upload panic" {
			t.Fatalf("expected panic to propagate, got %v", gotPanic)
		}
		if st := coord.Status(p); st.State != domain.PortStateClosed {
			t.Fatalf("expected port reset to closed after panic, got %s", st.State)
		}

		// Subsequent StartMonitor must succeed (port not wedged in uploading).
		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatalf("expected StartMonitor to succeed after panic recovery, got %v", err)
		}
		_ = coord.CloseAll(context.Background())
	})

	t.Run("panic in reopen during resume propagates and resets port to closed", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		opener := newFakeSerialOpener()
		var opens atomic.Int32
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
			if opens.Add(1) == 2 {
				panic("simulated reopen panic")
			}
			return newFakeSerialPort(), nil
		}

		coord := NewPortCoordinator(
			opener,
			WithClock(clk),
			WithReleaseGrace(10*time.Millisecond),
			WithPostResetSettle(10*time.Millisecond),
		)
		p := testPort(5)
		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatalf("StartMonitor failed: %v", err)
		}

		panicCh := make(chan any, 1)
		go func() {
			defer func() {
				panicCh <- recover()
			}()
			_, _ = coord.WithUploadLock(context.Background(), UploadLockRequest{
				Port:          p,
				ResumeMonitor: true,
			}, func(context.Context) (UploadOutcome, error) {
				return UploadOutcome{}, nil
			})
		}()

		for i := 0; i < 2; i++ {
			if !clk.WaitForWaiters(1, 2*time.Second) {
				t.Fatalf("expected timer waiter %d", i)
			}
			clk.Advance(10 * time.Millisecond)
		}

		gotPanic := <-panicCh
		if gotPanic != "simulated reopen panic" {
			t.Fatalf("expected reopen panic to propagate, got %v", gotPanic)
		}
		if st := coord.Status(p); st.State != domain.PortStateClosed {
			t.Fatalf("expected port reset to closed after reopen panic, got %s", st.State)
		}

		// Subsequent WithUploadLock must succeed (port not wedged in uploading).
		if _, err := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: p}, func(context.Context) (UploadOutcome, error) {
			return UploadOutcome{}, nil
		}); err != nil {
			t.Fatalf("expected WithUploadLock to succeed after reopen panic recovery, got %v", err)
		}
	})
}

func TestCoordinator_BoundedClosedSessionsReadLatestAndNilCtx(t *testing.T) {
	opener := newFakeSerialOpener()
	opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
		return nil, errors.New("port not found")
	}
	coord := NewPortCoordinator(opener)

	// Repeated failed opens across > maxClosedSessions distinct ports must bound map size.
	for i := 1; i <= maxClosedSessions+20; i++ {
		_, _ = coord.StartMonitor(nil, StartRequest{Port: testPort(i), BaudRate: 115200})
	}
	coord.mu.Lock()
	n := len(coord.sessions)
	coord.mu.Unlock()
	if n > maxClosedSessions {
		t.Fatalf("closed sessions = %d, want <= %d", n, maxClosedSessions)
	}

	// nil ctx safety on StopMonitor, WithUploadLock, CloseAll.
	p := testPort(1)
	if _, err := coord.StopMonitor(nil, p); err != nil {
		t.Fatalf("StopMonitor(nil ctx) error = %v", err)
	}
	if _, err := coord.WithUploadLock(nil, UploadLockRequest{Port: p}, func(context.Context) (UploadOutcome, error) {
		return UploadOutcome{}, nil
	}); err != nil {
		t.Fatalf("WithUploadLock(nil ctx) error = %v", err)
	}

	// ReadLatest returns the newest limit entries.
	port := newFakeSerialPort()
	opener2 := newFakeSerialOpener()
	opener2.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
	coord2 := NewPortCoordinator(opener2)
	if _, err := coord2.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
		t.Fatal(err)
	}
	port.Push([]byte("l1\nl2\nl3\nl4\nl5\n"))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && coord2.Status(p).Buffer.TotalEntries < 5 {
		time.Sleep(5 * time.Millisecond)
	}
	latest, err := coord2.ReadLatest(p, 2)
	if err != nil {
		t.Fatalf("ReadLatest error = %v", err)
	}
	if len(latest.Entries) != 2 || latest.Entries[0].Text != "l4" || latest.Entries[1].Text != "l5" {
		t.Fatalf("ReadLatest got %+v, want l4/l5", latest.Entries)
	}
	if err := coord2.CloseAll(nil); err != nil {
		t.Fatalf("CloseAll(nil ctx) error = %v", err)
	}
	if err := coord.CloseAll(nil); err != nil {
		t.Fatalf("CloseAll(nil ctx) error = %v", err)
	}
}

func TestCoordinator_WriteMonitor(t *testing.T) {
	p := testPort(7)

	t.Run("line endings defaults empty and bounds", func(t *testing.T) {
		opener := newFakeSerialOpener()
		port := newFakeSerialPort()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener)
		defer func() { _ = coord.CloseAll(context.Background()) }()

		// Closed port fast-fails.
		if _, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "AT"}); !domain.IsCode(err, domain.ErrPortBusyInState) {
			t.Fatalf("expected ErrPortBusyInState on closed port, got %v", err)
		}

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name   string
			data   string
			ending string
			want   string
			wantLE string
		}{
			{name: "default lf", data: "ping", ending: "", want: "ping\n", wantLE: LineEndingLF},
			{name: "explicit lf", data: "a", ending: LineEndingLF, want: "a\n", wantLE: LineEndingLF},
			{name: "crlf", data: "b", ending: LineEndingCRLF, want: "b\r\n", wantLE: LineEndingCRLF},
			{name: "cr", data: "c", ending: LineEndingCR, want: "c\r", wantLE: LineEndingCR},
			{name: "none", data: "d", ending: LineEndingNone, want: "d", wantLE: LineEndingNone},
			{name: "empty data with lf", data: "", ending: LineEndingLF, want: "\n", wantLE: LineEndingLF},
		}
		var totalWant strings.Builder
		for _, tc := range cases {
			res, err := coord.WriteMonitor(context.Background(), WriteRequest{
				Port:       p,
				Data:       tc.data,
				LineEnding: tc.ending,
			})
			if err != nil {
				t.Fatalf("%s: unexpected error: %v", tc.name, err)
			}
			if res.BytesWritten != len(tc.want) || res.LineEnding != tc.wantLE || res.Port != p {
				t.Fatalf("%s: got %+v, want bytes=%d le=%q", tc.name, res, len(tc.want), tc.wantLE)
			}
			totalWant.WriteString(tc.want)
		}
		if string(port.Written()) != totalWant.String() {
			t.Fatalf("wire bytes = %q, want %q", port.Written(), totalWant.String())
		}

		// Invalid line ending.
		if _, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "x", LineEnding: "bogus"}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("expected ErrValidation for invalid line_ending, got %v", err)
		}
		// Empty wire ("" + none) rejected.
		if _, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "", LineEnding: LineEndingNone}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("expected ErrValidation for empty wire payload, got %v", err)
		}
		// Exact MaxWriteBytes accepted (4095 + '\n' = 4096).
		if res, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: strings.Repeat("x", MaxWriteBytes-1), LineEnding: LineEndingLF}); err != nil || res.BytesWritten != MaxWriteBytes {
			t.Fatalf("expected %d wire bytes accepted, got res=%+v err=%v", MaxWriteBytes, res, err)
		}
		// MaxWriteBytes+1 rejected (4096 + '\n' = 4097).
		if _, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: strings.Repeat("x", MaxWriteBytes), LineEnding: LineEndingLF}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("expected ErrValidation for %d wire bytes, got %v", MaxWriteBytes+1, err)
		}
		// nil ctx works.
		if _, err := coord.WriteMonitor(nil, WriteRequest{Port: p, Data: "ok", LineEnding: LineEndingNone}); err != nil {
			t.Fatalf("WriteMonitor(nil ctx) error = %v", err)
		}
	})

	t.Run("short write loop guards and partial error details", func(t *testing.T) {
		opener := newFakeSerialOpener()
		port := newFakeSerialPort()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener)
		defer func() { _ = coord.CloseAll(context.Background()) }()

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}

		// Short write succeeds across 3 chunks.
		port.onWrite = func(data []byte) (int, error) {
			if len(data) > 2 {
				return 2, nil
			}
			return len(data), nil
		}
		res, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "abcdef", LineEnding: LineEndingNone})
		if err != nil || res.BytesWritten != 6 {
			t.Fatalf("short write got res=%+v err=%v, want 6/nil", res, err)
		}

		// n==0 && err==nil guard -> ErrInternal.
		port.onWrite = func([]byte) (int, error) { return 0, nil }
		if _, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "xy", LineEnding: LineEndingNone}); !domain.IsCode(err, domain.ErrInternal) {
			t.Fatalf("expected ErrInternal for zero-progress write, got %v", err)
		}

		// Out-of-bounds n guard -> ErrInternal.
		port.onWrite = func(data []byte) (int, error) { return len(data) + 1, nil }
		if _, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "xy", LineEnding: LineEndingNone}); !domain.IsCode(err, domain.ErrInternal) {
			t.Fatalf("expected ErrInternal for invalid write count, got %v", err)
		}

		// Partial write followed by classified port error carries bytes_written in DoctorError.Details.
		call := 0
		port.onWrite = func(data []byte) (int, error) {
			call++
			if call == 1 {
				return 2, nil
			}
			return 1, errors.New("permission denied")
		}
		partRes, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "hello", LineEnding: LineEndingNone})
		if err == nil || partRes.BytesWritten != 3 {
			t.Fatalf("partial write got res=%+v err=%v, want 3/error", partRes, err)
		}
		docErr, ok := domain.AsDoctorError(err)
		if !ok || docErr.Details["bytes_written"] != 3 {
			t.Fatalf("expected DoctorError details bytes_written=3, got %v", err)
		}

		// Partial write followed by unclassified error preserves partial BytesWritten and error.
		port.onWrite = func(data []byte) (int, error) {
			return 1, errors.New("transport reset")
		}
		unclassRes, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "hello", LineEnding: LineEndingNone})
		if err == nil || unclassRes.BytesWritten != 1 || err.Error() != "transport reset" {
			t.Fatalf("unclassified partial write got res=%+v err=%v, want 1/'transport reset'", unclassRes, err)
		}
	})

	t.Run("opening in-flight and uploading fast-fail plus concurrent serialization", func(t *testing.T) {
		openEntered := make(chan struct{})
		releaseOpen := make(chan struct{})
		port := newFakeSerialPort()
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
			close(openEntered)
			<-releaseOpen
			return port, nil
		}
		coord := NewPortCoordinator(opener, WithReleaseGrace(0))
		defer func() { _ = coord.CloseAll(context.Background()) }()

		startDone := make(chan error, 1)
		go func() {
			_, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200})
			startDone <- err
		}()
		<-openEntered

		// While StartMonitor has state=monitoring but port==nil, WriteMonitor fast-fails.
		if _, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "hi"}); !domain.IsCode(err, domain.ErrPortBusyInState) {
			t.Fatalf("expected ErrPortBusyInState during in-flight StartMonitor, got %v", err)
		}
		close(releaseOpen)
		if err := <-startDone; err != nil {
			t.Fatal(err)
		}

		// Concurrent writes are serialized by s.writeMu.
		port.onWrite = func(data []byte) (int, error) {
			time.Sleep(5 * time.Millisecond)
			return len(data), nil
		}
		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "msg"}); err != nil {
					t.Errorf("concurrent write failed: %v", err)
				}
			}()
		}
		wg.Wait()
		if port.maxWriters.Load() != 1 {
			t.Fatalf("expected max concurrent writers=1, got %d", port.maxWriters.Load())
		}

		// Blocked write is interrupted without deadlocking StopMonitor.
		writeEntered := make(chan struct{})
		releaseWrite := make(chan struct{})
		port.onWrite = func(data []byte) (int, error) {
			close(writeEntered)
			<-releaseWrite
			return 1, nil
		}
		writeErrCh := make(chan error, 1)
		go func() {
			_, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "ab", LineEnding: LineEndingNone})
			writeErrCh <- err
		}()
		<-writeEntered
		stopDone := make(chan error, 1)
		go func() {
			_, err := coord.StopMonitor(context.Background(), p)
			stopDone <- err
		}()
		// StopMonitor must complete even while write is blocked!
		select {
		case err := <-stopDone:
			if err != nil {
				t.Fatalf("StopMonitor failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("StopMonitor deadlocked waiting on blocked WriteMonitor")
		}
		close(releaseWrite)
		if wErr := <-writeErrCh; !domain.IsCode(wErr, domain.ErrPortBusyInState) {
			t.Fatalf("expected ErrPortBusyInState when session stopped mid-write, got %v", wErr)
		}

		// Write during uploading fast-fails.
		_, err := coord.WithUploadLock(context.Background(), UploadLockRequest{Port: p}, func(ctx context.Context) (UploadOutcome, error) {
			if _, wErr := coord.WriteMonitor(ctx, WriteRequest{Port: p, Data: "nope"}); !domain.IsCode(wErr, domain.ErrPortBusyInState) {
				t.Errorf("expected ErrPortBusyInState during upload, got %v", wErr)
			}
			return UploadOutcome{}, nil
		})
		if err != nil {
			t.Fatalf("WithUploadLock failed: %v", err)
		}
	})

	t.Run("canceled context fast-fails before acquiring writeMu", func(t *testing.T) {
		port := newFakeSerialPort()
		writeStarted := make(chan struct{})
		releaseWrite := make(chan struct{})
		port.onWrite = func(b []byte) (int, error) {
			close(writeStarted)
			<-releaseWrite
			return len(b), nil
		}
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener)
		defer func() { _ = coord.CloseAll(context.Background()) }()

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}
		holderDone := make(chan error, 1)
		go func() {
			_, err := coord.WriteMonitor(context.Background(), WriteRequest{Port: p, Data: "hold"})
			holderDone <- err
		}()
		<-writeStarted

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		doneCh := make(chan error, 1)
		go func() {
			_, wErr := coord.WriteMonitor(canceledCtx, WriteRequest{Port: p, Data: "fast-fail"})
			if !errors.Is(wErr, context.Canceled) {
				doneCh <- fmt.Errorf("WriteMonitor with canceled ctx err = %v, want context.Canceled", wErr)
				return
			}
			_, rErr := coord.ResetMonitor(canceledCtx, ResetRequest{Port: p, Mode: ResetModeESP32, PulseMS: 10})
			if !errors.Is(rErr, context.Canceled) {
				doneCh <- fmt.Errorf("ResetMonitor with canceled ctx err = %v, want context.Canceled", rErr)
				return
			}
			doneCh <- nil
		}()

		select {
		case err := <-doneCh:
			if err != nil {
				close(releaseWrite)
				<-holderDone
				t.Fatal(err)
			}
		case <-time.After(500 * time.Millisecond):
			close(releaseWrite)
			<-holderDone
			t.Fatal("canceled ctx waited on writeMu instead of fast-failing")
		}

		close(releaseWrite)
		if err := <-holderDone; err != nil {
			t.Fatalf("holder WriteMonitor failed: %v", err)
		}
	})
}

func TestCoordinator_ResetMonitor(t *testing.T) {
	p := testPort(8)

	t.Run("modes sequence and pulse bounds", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		port := newFakeSerialPort()
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener, WithClock(clk))
		defer func() { _ = coord.CloseAll(context.Background()) }()

		// Closed port fast-fails.
		if _, err := coord.ResetMonitor(context.Background(), ResetRequest{Port: p}); !domain.IsCode(err, domain.ErrPortBusyInState) {
			t.Fatalf("expected ErrPortBusyInState on closed port, got %v", err)
		}

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}

		// Invalid mode and pulse bounds.
		if _, err := coord.ResetMonitor(context.Background(), ResetRequest{Port: p, Mode: "invalid"}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("expected ErrValidation for invalid mode, got %v", err)
		}
		for _, badPulse := range []int{-1, 9, 1001} {
			if _, err := coord.ResetMonitor(context.Background(), ResetRequest{Port: p, PulseMS: badPulse}); !domain.IsCode(err, domain.ErrValidation) {
				t.Fatalf("expected ErrValidation for pulse_ms=%d, got %v", badPulse, err)
			}
		}

		runMode := func(mode string, pulseMS, wantPulse int, wantEvents []modemEvent) {
			t.Helper()
			port.ioMu.Lock()
			port.modemEvents = nil
			port.ioMu.Unlock()

			done := make(chan struct {
				res ResetResult
				err error
			}, 1)
			go func() {
				res, err := coord.ResetMonitor(context.Background(), ResetRequest{Port: p, Mode: mode, PulseMS: pulseMS})
				done <- struct {
					res ResetResult
					err error
				}{res, err}
			}()
			if !clk.WaitForWaiters(1, 2*time.Second) {
				t.Fatalf("mode %q: expected fake clock waiter for pulse", mode)
			}
			// Advancing by wantPulse-1ms must NOT complete.
			clk.Advance(time.Duration(wantPulse-1) * time.Millisecond)
			select {
			case out := <-done:
				t.Fatalf("mode %q: reset finished early: %+v", mode, out)
			case <-time.After(20 * time.Millisecond):
			}
			clk.Advance(time.Millisecond)
			out := <-done
			if out.err != nil {
				t.Fatalf("mode %q: unexpected error: %v", mode, out.err)
			}
			wantMode := mode
			if wantMode == "" {
				wantMode = ResetModeESP32
			}
			if out.res.Mode != wantMode || out.res.PulseMS != wantPulse || out.res.Port != p {
				t.Fatalf("mode %q: got %+v, want mode=%q pulse=%d", mode, out.res, wantMode, wantPulse)
			}
			got := port.ModemEvents()
			if len(got) != len(wantEvents) {
				t.Fatalf("mode %q: events=%+v, want %+v", mode, got, wantEvents)
			}
			for i := range wantEvents {
				if got[i] != wantEvents[i] {
					t.Fatalf("mode %q: event[%d]=%+v, want %+v", mode, i, got[i], wantEvents[i])
				}
			}
		}

		runMode("", 0, DefaultResetPulseMS, []modemEvent{
			{line: "DTR", value: false},
			{line: "RTS", value: true},
			{line: "RTS", value: false},
		})
		runMode(ResetModeESP32, MinResetPulseMS, MinResetPulseMS, []modemEvent{
			{line: "DTR", value: false},
			{line: "RTS", value: true},
			{line: "RTS", value: false},
		})
		runMode(ResetModeDTR, MaxResetPulseMS, MaxResetPulseMS, []modemEvent{
			{line: "DTR", value: true},
			{line: "DTR", value: false},
		})
		runMode(ResetModeRTS, 50, 50, []modemEvent{
			{line: "RTS", value: true},
			{line: "RTS", value: false},
		})
	})

	t.Run("caller ctx cancel during pulse deasserts and returns ctx error verbatim", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		port := newFakeSerialPort()
		port.onSetRTS = func(rts bool) error {
			if !rts {
				return errors.New("deassert failure should not overwrite ctx error")
			}
			return nil
		}
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener, WithClock(clk))
		defer func() { _ = coord.CloseAll(context.Background()) }()

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			_, err := coord.ResetMonitor(ctx, ResetRequest{Port: p, Mode: ResetModeESP32, PulseMS: 500})
			errCh <- err
		}()
		if !clk.WaitForWaiters(1, 2*time.Second) {
			t.Fatal("expected pulse waiter")
		}
		cancel()
		err := <-errCh
		if err != context.Canceled {
			t.Fatalf("expected verbatim context.Canceled, got %v", err)
		}
		ev := port.ModemEvents()
		if len(ev) != 3 || ev[2] != (modemEvent{line: "RTS", value: false}) {
			t.Fatalf("expected best-effort RTS(false) de-assertion, got %+v", ev)
		}
	})

	t.Run("StopMonitor during pulse deasserts and returns ErrPortBusyInState", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		port := newFakeSerialPort()
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener, WithClock(clk))
		defer func() { _ = coord.CloseAll(context.Background()) }()

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}

		errCh := make(chan error, 1)
		go func() {
			_, err := coord.ResetMonitor(context.Background(), ResetRequest{Port: p, Mode: ResetModeDTR, PulseMS: 500})
			errCh <- err
		}()
		if !clk.WaitForWaiters(1, 2*time.Second) {
			t.Fatal("expected pulse waiter")
		}
		if _, err := coord.StopMonitor(context.Background(), p); err != nil {
			t.Fatalf("StopMonitor failed: %v", err)
		}
		err := <-errCh
		if !domain.IsCode(err, domain.ErrPortBusyInState) {
			t.Fatalf("expected ErrPortBusyInState, got %v", err)
		}
		ev := port.ModemEvents()
		if len(ev) != 2 || ev[1] != (modemEvent{line: "DTR", value: false}) {
			t.Fatalf("expected best-effort DTR(false) de-assertion, got %+v", ev)
		}
	})

	t.Run("opening in-flight fast-fail", func(t *testing.T) {
		openEntered := make(chan struct{})
		releaseOpen := make(chan struct{})
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) {
			close(openEntered)
			<-releaseOpen
			return newFakeSerialPort(), nil
		}
		coord := NewPortCoordinator(opener)
		defer func() { _ = coord.CloseAll(context.Background()) }()

		done := make(chan error, 1)
		go func() {
			_, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200})
			done <- err
		}()
		<-openEntered
		if _, err := coord.ResetMonitor(context.Background(), ResetRequest{Port: p}); !domain.IsCode(err, domain.ErrPortBusyInState) {
			t.Fatalf("expected ErrPortBusyInState during in-flight StartMonitor, got %v", err)
		}
		close(releaseOpen)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestCoordinator_ReadMonitorLongPoll(t *testing.T) {
	p := testPort(9)

	t.Run("validation bounds and regex", func(t *testing.T) {
		coord := NewPortCoordinator(newFakeSerialOpener())
		for _, badWait := range []int{-1, MaxWaitMS + 1} {
			if _, err := coord.ReadMonitor(context.Background(), ReadRequest{Port: p, WaitMS: badWait}); !domain.IsCode(err, domain.ErrValidation) {
				t.Fatalf("expected ErrValidation for wait_ms=%d, got %v", badWait, err)
			}
		}
		if _, err := coord.ReadMonitor(context.Background(), ReadRequest{Port: p, UntilPattern: strings.Repeat("a", MaxUntilPatternLen+1)}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("expected ErrValidation for oversized until_pattern, got %v", err)
		}
		if _, err := coord.ReadMonitor(context.Background(), ReadRequest{Port: p, UntilPattern: "[unclosed"}); !domain.IsCode(err, domain.ErrValidation) {
			t.Fatalf("expected ErrValidation for invalid regex, got %v", err)
		}
	})

	t.Run("immediate wake on push and timeout with fake clock", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		port := newFakeSerialPort()
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener, WithClock(clk))
		defer func() { _ = coord.CloseAll(context.Background()) }()

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}

		// Wake immediately when a line arrives.
		resCh := make(chan struct {
			res ReadResult
			err error
		}, 1)
		go func() {
			res, err := coord.ReadMonitor(context.Background(), ReadRequest{Port: p, WaitMS: 2000})
			resCh <- struct {
				res ReadResult
				err error
			}{res, err}
		}()
		if !clk.WaitForWaiters(1, 2*time.Second) {
			t.Fatal("expected deadline waiter")
		}
		port.Push([]byte("hello wake\n"))
		out := <-resCh
		if out.err != nil || len(out.res.Entries) != 1 || out.res.Entries[0].Text != "hello wake" || out.res.Matched {
			t.Fatalf("unexpected wake result: %+v err=%v", out.res, out.err)
		}

		// Timeout with fake clock returns Matched=false and err=nil.
		timeoutCh := make(chan struct {
			res ReadResult
			err error
		}, 1)
		go func() {
			res, err := coord.ReadMonitor(context.Background(), ReadRequest{
				Port:         p,
				Since:        out.res.NextCursor,
				WaitMS:       300,
				UntilPattern: "READY",
			})
			timeoutCh <- struct {
				res ReadResult
				err error
			}{res, err}
		}()
		if !clk.WaitForWaiters(2, 2*time.Second) {
			t.Fatal("expected timeout waiter")
		}
		clk.Advance(300 * time.Millisecond)
		tOut := <-timeoutCh
		if tOut.err != nil || tOut.res.Matched || len(tOut.res.Entries) != 0 {
			t.Fatalf("unexpected timeout result: %+v err=%v", tOut.res, tOut.err)
		}
	})

	t.Run("until_pattern across lines and limit saturation", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		port := newFakeSerialPort()
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener, WithClock(clk))
		defer func() { _ = coord.CloseAll(context.Background()) }()

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}

		port.Push([]byte("l1\nl2\nl3\nREADY: ok\n"))
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && coord.Status(p).Buffer.TotalEntries < 4 {
			time.Sleep(5 * time.Millisecond)
		}
		// Limit=2 forces page saturation scanning across pages while keeping tail containing READY.
		res, err := coord.ReadMonitor(context.Background(), ReadRequest{
			Port:         p,
			Since:        0,
			Limit:        2,
			WaitMS:       1000,
			UntilPattern: "^READY:",
		})
		if err != nil {
			t.Fatalf("ReadMonitor error = %v", err)
		}
		if !res.Matched || len(res.Entries) != 2 || res.Entries[1].Text != "READY: ok" || res.NextCursor != 4 {
			t.Fatalf("unexpected saturated pattern match: %+v", res)
		}
	})

	t.Run("ctx cancel and StopMonitor mid-wait drains partial", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		port := newFakeSerialPort()
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener, WithClock(clk))
		defer func() { _ = coord.CloseAll(context.Background()) }()

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}

		// Caller ctx cancel returns ctx.Err() verbatim.
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			_, err := coord.ReadMonitor(ctx, ReadRequest{Port: p, WaitMS: 2000})
			errCh <- err
		}()
		if !clk.WaitForWaiters(1, 2*time.Second) {
			t.Fatal("expected read waiter")
		}
		cancel()
		if err := <-errCh; err != context.Canceled {
			t.Fatalf("expected context.Canceled, got %v", err)
		}

		// StopMonitor mid-wait wakes watcher and drains flushed partial line.
		resCh := make(chan struct {
			res ReadResult
			err error
		}, 1)
		go func() {
			res, err := coord.ReadMonitor(context.Background(), ReadRequest{
				Port:         p,
				WaitMS:       2000,
				UntilPattern: "FINAL_PARTIAL",
			})
			resCh <- struct {
				res ReadResult
				err error
			}{res, err}
		}()
		if !clk.WaitForWaiters(2, 2*time.Second) {
			t.Fatal("expected second read waiter")
		}
		port.Push([]byte("FINAL_PARTIAL"))
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && coord.Status(p).Buffer.TotalBytes < uint64(len("FINAL_PARTIAL")) {
			time.Sleep(5 * time.Millisecond)
		}
		if _, err := coord.StopMonitor(context.Background(), p); err != nil {
			t.Fatalf("StopMonitor failed: %v", err)
		}
		out := <-resCh
		if out.err != nil || !out.res.Matched || len(out.res.Entries) != 1 || out.res.Entries[0].Text != "FINAL_PARTIAL" {
			t.Fatalf("expected flushed FINAL_PARTIAL match on stop, got %+v err=%v", out.res, out.err)
		}
	})

	t.Run("sustained full-page flood respects deadline and ctx cancel", func(t *testing.T) {
		clk := newFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
		port := newFakeSerialPort()
		opener := newFakeSerialOpener()
		opener.onOpen = func(context.Context, OpenConfig) (SerialPort, error) { return port, nil }
		coord := NewPortCoordinator(opener, WithClock(clk), WithBufferConfig(RingBufferConfig{
			MaxBytes:   64 * 1024,
			MaxEntries: 4096,
		}))
		defer func() { _ = coord.CloseAll(context.Background()) }()

		if _, err := coord.StartMonitor(context.Background(), StartRequest{Port: p, BaudRate: 115200}); err != nil {
			t.Fatal(err)
		}

		// Grab the port buffer directly to sustain continuous full-page unmatched entries deterministically.
		key, err := fsguard.NormalizePortKey(p)
		if err != nil {
			t.Fatal(err)
		}
		coord.mu.Lock()
		buf := coord.sessions[key].buf
		coord.mu.Unlock()

		stopFlood := make(chan struct{})
		floodDone := make(chan struct{})
		go func() {
			defer close(floodDone)
			line := []byte("flood line\n")
			for {
				select {
				case <-stopFlood:
					return
				default:
					buf.Append(line, clk.Now())
				}
			}
		}()
		defer func() {
			close(stopFlood)
			<-floodDone
		}()

		// 1. Deadline expiring under sustained full-page saturation must exit promptly with Matched=false.
		buf.Append(bytes.Repeat([]byte("spam\n"), 200), clk.Now())

		resCh := make(chan struct {
			res ReadResult
			err error
		}, 1)
		go func() {
			res, rErr := coord.ReadMonitor(context.Background(), ReadRequest{
				Port:         p,
				Since:        0,
				Limit:        1,
				WaitMS:       200,
				UntilPattern: "NEVER_MATCHES",
			})
			resCh <- struct {
				res ReadResult
				err error
			}{res, rErr}
		}()
		if !clk.WaitForWaiters(1, 2*time.Second) {
			t.Fatal("expected deadline waiter for flood deadline test")
		}
		clk.Advance(200 * time.Millisecond)

		select {
		case out := <-resCh:
			if out.err != nil || out.res.Matched || len(out.res.Entries) != 1 {
				t.Fatalf("unexpected flood deadline result: res=%+v err=%v", out.res, out.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("ReadMonitor livelocked under sustained full-page flood after deadline expired")
		}

		// 2. Canceled ctx must exit promptly with context.Canceled despite full-page saturation.
		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel()
		errCh := make(chan error, 1)
		go func() {
			_, rErr := coord.ReadMonitor(cancelCtx, ReadRequest{
				Port:         p,
				Since:        0,
				Limit:        1,
				WaitMS:       5000,
				UntilPattern: "NEVER_MATCHES",
			})
			errCh <- rErr
		}()

		select {
		case rErr := <-errCh:
			if rErr != context.Canceled {
				t.Fatalf("expected context.Canceled under flood, got %v", rErr)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("ReadMonitor livelocked under sustained full-page flood after ctx cancel")
		}
	})
}
