package execx

import (
	"bytes"
	"sync"
)

// LimitedBuffer is a concurrency-safe io.Writer that retains at most Limit bytes
// and discards any overflow without returning a write error so subprocess pipes
// never deadlock.
type LimitedBuffer struct {
	mu           sync.Mutex
	limit        int
	buf          bytes.Buffer
	truncated    bool
	totalWritten int64
}

// NewLimitedBuffer creates a LimitedBuffer retaining at most limit bytes.
func NewLimitedBuffer(limit int) *LimitedBuffer {
	if limit < 0 {
		limit = 0
	}
	return &LimitedBuffer{limit: limit}
}

// Write appends up to the remaining capacity and discards any overflow.
func (b *LimitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.totalWritten += int64(len(p))
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

// Bytes returns a copy of the captured bytes.
func (b *LimitedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()

	out := make([]byte, b.buf.Len())
	copy(out, b.buf.Bytes())
	return out
}

// TakeBytes transfers ownership of the captured bytes without copying and resets the buffer.
func (b *LimitedBuffer) TakeBytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()

	out := b.buf.Bytes()
	b.buf = bytes.Buffer{}
	return out
}

// String returns the captured output as a string.
func (b *LimitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Truncated reports whether any written bytes were discarded due to the limit.
func (b *LimitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

// TotalWritten returns the total number of bytes written, including discarded bytes.
func (b *LimitedBuffer) TotalWritten() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.totalWritten
}
