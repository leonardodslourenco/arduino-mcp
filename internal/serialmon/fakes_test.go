package serialmon

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

type fakeWaiter struct {
	deadline time.Time
	ch       chan time.Time
}

type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []*fakeWaiter
	notify  chan struct{}
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{
		now:    start,
		notify: make(chan struct{}, 1),
	}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.waiters = append(c.waiters, &fakeWaiter{
		deadline: c.now.Add(d),
		ch:       ch,
	})
	select {
	case c.notify <- struct{}{}:
	default:
	}
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var remaining []*fakeWaiter
	for _, w := range c.waiters {
		if !w.deadline.After(c.now) {
			w.ch <- c.now
			continue
		}
		remaining = append(remaining, w)
	}
	c.waiters = remaining
	c.mu.Unlock()
}

func (c *fakeClock) Waiters() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiters)
}

func (c *fakeClock) WaitForWaiters(n int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if c.Waiters() >= n {
			return true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false
		}
		select {
		case <-c.notify:
		case <-time.After(min(remaining, 10*time.Millisecond)):
		}
	}
}

type readEvent struct {
	data []byte
	err  error
}

type fakeSerialPort struct {
	events      chan readEvent
	closeCh     chan struct{}
	closeOnce   sync.Once
	closeCount  atomic.Int32
	closeErr    error
	stuckRead   bool
	readEntered chan struct{}
	enterOnce   sync.Once
	unblockCh   chan struct{}
}

func newFakeSerialPort() *fakeSerialPort {
	return &fakeSerialPort{
		events:      make(chan readEvent, 64),
		closeCh:     make(chan struct{}),
		readEntered: make(chan struct{}),
		unblockCh:   make(chan struct{}),
	}
}

func (p *fakeSerialPort) Push(data []byte) {
	cp := make([]byte, len(data))
	copy(cp, data)
	p.events <- readEvent{data: cp}
}

func (p *fakeSerialPort) PushTimeout() {
	p.events <- readEvent{}
}

func (p *fakeSerialPort) PushError(err error) {
	p.events <- readEvent{err: err}
}

func (p *fakeSerialPort) Unblock() {
	select {
	case <-p.unblockCh:
	default:
		close(p.unblockCh)
	}
}

func (p *fakeSerialPort) Read(buf []byte) (int, error) {
	p.enterOnce.Do(func() {
		close(p.readEntered)
	})
	if p.stuckRead {
		<-p.unblockCh
		return 0, io.EOF
	}
	select {
	case <-p.closeCh:
		return 0, io.EOF
	case ev := <-p.events:
		if len(ev.data) > 0 {
			n := copy(buf, ev.data)
			return n, ev.err
		}
		return 0, ev.err
	}
}

func (p *fakeSerialPort) Close() error {
	p.closeCount.Add(1)
	p.closeOnce.Do(func() {
		close(p.closeCh)
	})
	return p.closeErr
}

type openRecord struct {
	cfg OpenConfig
}

type fakeSerialOpener struct {
	mu     sync.Mutex
	opens  []openRecord
	onOpen func(ctx context.Context, cfg OpenConfig) (SerialPort, error)
}

func newFakeSerialOpener() *fakeSerialOpener {
	return &fakeSerialOpener{
		onOpen: func(context.Context, OpenConfig) (SerialPort, error) {
			return newFakeSerialPort(), nil
		},
	}
}

func (o *fakeSerialOpener) Open(ctx context.Context, cfg OpenConfig) (SerialPort, error) {
	o.mu.Lock()
	o.opens = append(o.opens, openRecord{cfg: cfg})
	fn := o.onOpen
	o.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if fn == nil {
		return nil, errors.New("no onOpen handler configured")
	}
	return fn(ctx, cfg)
}

func (o *fakeSerialOpener) OpenCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.opens)
}

func (o *fakeSerialOpener) Opens() []openRecord {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]openRecord, len(o.opens))
	copy(out, o.opens)
	return out
}
