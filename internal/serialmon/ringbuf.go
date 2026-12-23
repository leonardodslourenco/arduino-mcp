package serialmon

import (
	"sync"
	"time"
)

const (
	// DefaultMaxBytes is the default per-port retained line-byte cap (1 MiB).
	DefaultMaxBytes = 1 * 1024 * 1024
	// HardMaxBytes is the absolute maximum allowed per-port retained byte cap (8 MiB).
	HardMaxBytes = 8 * 1024 * 1024
	// DefaultMaxEntries is the default maximum number of retained log entries per port.
	DefaultMaxEntries = 4096
	// HardMaxEntries is the absolute maximum allowed retained log entries per port.
	HardMaxEntries = 65536
	// DefaultMaxLineBytes is the default maximum length of a single line before partial flush (4 KiB).
	DefaultMaxLineBytes = 4 * 1024
	// DefaultIdleFlush is the default idle duration before flushing an unterminated partial line.
	DefaultIdleFlush = 250 * time.Millisecond
	// RawTailBytes is the fixed size of the rolling raw-byte window for baud-rate analysis (4 KiB).
	RawTailBytes = 4 * 1024
)

// RingBufferConfig configures bounded memory limits for a serial port RingBuffer.
type RingBufferConfig struct {
	MaxBytes     int
	MaxEntries   int
	MaxLineBytes int
	IdleFlush    time.Duration
}

// NormalizeRingBufferConfig validates and clamps configuration values to safe bounds.
func NormalizeRingBufferConfig(cfg RingBufferConfig) RingBufferConfig {
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = DefaultMaxBytes
	} else if cfg.MaxBytes > HardMaxBytes {
		cfg.MaxBytes = HardMaxBytes
	}
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = DefaultMaxEntries
	} else if cfg.MaxEntries > HardMaxEntries {
		cfg.MaxEntries = HardMaxEntries
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = DefaultMaxLineBytes
	}
	if cfg.MaxLineBytes > cfg.MaxBytes {
		cfg.MaxLineBytes = cfg.MaxBytes
	}
	if cfg.IdleFlush <= 0 {
		cfg.IdleFlush = DefaultIdleFlush
	}
	return cfg
}

// LogEntry is a single buffered line (or flushed partial chunk) from a serial port.
type LogEntry struct {
	Seq       uint64    `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Text      string    `json:"text"`
	Partial   bool      `json:"partial,omitempty"`
}

// ReadResult is returned by RingBuffer.Read with monotonic cursor metadata.
type ReadResult struct {
	Entries         []LogEntry `json:"entries"`
	NextCursor      uint64     `json:"next_cursor"`
	OldestAvailable uint64     `json:"oldest_available"`
	CursorTruncated bool       `json:"cursor_truncated"`
	DroppedEntries  uint64     `json:"dropped_entries"`
}

// BufferStats summarizes current capacity usage and lifetime counters of a RingBuffer.
type BufferStats struct {
	Entries        int       `json:"entries"`
	Bytes          int       `json:"bytes"`
	TotalBytes     uint64    `json:"total_bytes"`
	TotalEntries   uint64    `json:"total_entries"`
	DroppedEntries uint64    `json:"dropped_entries"`
	LastSeq        uint64    `json:"last_seq"`
	OldestSeq      uint64    `json:"oldest_seq"`
	LastByteAt     time.Time `json:"last_byte_at,omitempty"`
	HasPartial     bool      `json:"has_partial"`
	RawTailWrapped bool      `json:"raw_tail_wrapped"`
}

// RingBuffer is a concurrency-safe, memory-bounded line buffer with a fixed 4 KiB raw tail.
type RingBuffer struct {
	mu sync.Mutex

	maxBytes     int
	maxEntries   int
	maxLineBytes int
	idleFlush    time.Duration

	entries        []LogEntry
	bytes          int
	lastSeq        uint64
	totalEntries   uint64
	droppedEntries uint64
	totalBytes     uint64
	lastByteAt     time.Time

	partial          []byte
	partialStartedAt time.Time
	pendingCR        bool

	rawTail        [RawTailBytes]byte
	rawTailPos     int
	rawTailLen     int
	rawTailWrapped bool
}

// NewRingBuffer creates a bounded RingBuffer with validated/clamped limits.
func NewRingBuffer(cfg RingBufferConfig) *RingBuffer {
	norm := NormalizeRingBufferConfig(cfg)
	return &RingBuffer{
		maxBytes:     norm.MaxBytes,
		maxEntries:   norm.MaxEntries,
		maxLineBytes: norm.MaxLineBytes,
		idleFlush:    norm.IdleFlush,
	}
}

// Append ingests raw serial bytes, updating the rolling raw tail and splitting lines.
// Partial lines exceeding MaxLineBytes are flushed immediately with Partial=true.
func (r *RingBuffer) Append(data []byte, now time.Time) {
	if len(data) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	r.appendRawTailLocked(data)
	r.totalBytes += uint64(len(data))
	r.lastByteAt = now

	for _, b := range data {
		if r.pendingCR {
			r.pendingCR = false
			if b == '\n' {
				continue
			}
		}
		if b == '\r' {
			r.emitLineLocked(string(r.partial), false, now)
			r.resetPartialLocked()
			r.pendingCR = true
			continue
		}
		if b == '\n' {
			r.emitLineLocked(string(r.partial), false, now)
			r.resetPartialLocked()
			continue
		}
		if len(r.partial) == 0 {
			r.partialStartedAt = now
		}
		r.partial = append(r.partial, b)
		if len(r.partial) >= r.maxLineBytes {
			r.emitLineLocked(string(r.partial), true, now)
			r.resetPartialLocked()
		}
	}
}

// FlushIfIdle flushes any buffered partial line if no bytes have arrived for IdleFlush.
func (r *RingBuffer) FlushIfIdle(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.partial) == 0 {
		return false
	}
	ref := r.lastByteAt
	if ref.IsZero() {
		ref = r.partialStartedAt
	}
	if ref.IsZero() || now.Sub(ref) < r.idleFlush {
		return false
	}
	r.emitLineLocked(string(r.partial), true, now)
	r.resetPartialLocked()
	return true
}

// FlushPartial immediately flushes any buffered partial line with Partial=true.
func (r *RingBuffer) FlushPartial(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.partial) == 0 {
		return false
	}
	r.emitLineLocked(string(r.partial), true, now)
	r.resetPartialLocked()
	return true
}

// Read returns entries with Seq > since (capped by limit if limit > 0) along with
// cursor continuity and eviction metadata.
func (r *RingBuffer) Read(since uint64, limit int) ReadResult {
	r.mu.Lock()
	defer r.mu.Unlock()

	res := ReadResult{
		DroppedEntries: r.droppedEntries,
	}

	if len(r.entries) == 0 {
		if r.lastSeq > 0 {
			// Empty-after-eviction: oldest available points past lastSeq.
			res.OldestAvailable = r.lastSeq + 1
			res.NextCursor = r.lastSeq
			if since < r.lastSeq {
				res.CursorTruncated = true
			}
		}
		return res
	}

	oldest := r.entries[0].Seq
	res.OldestAvailable = oldest
	if since < oldest-1 {
		res.CursorTruncated = true
	}

	if since >= r.lastSeq {
		res.NextCursor = r.lastSeq
		return res
	}

	// Find first entry with Seq > since.
	startIdx := 0
	if since >= oldest {
		offset := int(since - oldest + 1)
		if offset >= 0 && offset < len(r.entries) {
			startIdx = offset
		} else {
			res.NextCursor = r.lastSeq
			return res
		}
	}

	endIdx := len(r.entries)
	if limit > 0 && limit < endIdx-startIdx {
		endIdx = startIdx + limit
	}

	count := endIdx - startIdx
	out := make([]LogEntry, count)
	copy(out, r.entries[startIdx:endIdx])
	res.Entries = out
	res.NextCursor = out[count-1].Seq
	return res
}

// RawTail returns a defensive copy of up to the latest RawTailBytes in chronological order.
func (r *RingBuffer) RawTail() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.rawTailLen == 0 {
		return nil
	}
	out := make([]byte, r.rawTailLen)
	if !r.rawTailWrapped {
		copy(out, r.rawTail[:r.rawTailLen])
		return out
	}
	firstLen := RawTailBytes - r.rawTailPos
	copy(out, r.rawTail[r.rawTailPos:])
	copy(out[firstLen:], r.rawTail[:r.rawTailPos])
	return out
}

// RawTailWrapped reports whether the 4 KiB raw tail ring has wrapped at least once.
func (r *RingBuffer) RawTailWrapped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rawTailWrapped
}

// SnapshotLines returns a copy of the latest maxLines entries (all entries if maxLines <= 0).
func (r *RingBuffer) SnapshotLines(maxLines int) []LogEntry {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := len(r.entries)
	if n == 0 {
		return nil
	}
	start := 0
	if maxLines > 0 && n > maxLines {
		start = n - maxLines
	}
	out := make([]LogEntry, n-start)
	copy(out, r.entries[start:])
	return out
}

// Stats returns a consistent snapshot of buffer usage and lifetime counters.
func (r *RingBuffer) Stats() BufferStats {
	r.mu.Lock()
	defer r.mu.Unlock()

	var oldest uint64
	if len(r.entries) > 0 {
		oldest = r.entries[0].Seq
	} else if r.lastSeq > 0 {
		oldest = r.lastSeq + 1
	}
	return BufferStats{
		Entries:        len(r.entries),
		Bytes:          r.bytes,
		TotalBytes:     r.totalBytes,
		TotalEntries:   r.totalEntries,
		DroppedEntries: r.droppedEntries,
		LastSeq:        r.lastSeq,
		OldestSeq:      oldest,
		LastByteAt:     r.lastByteAt,
		HasPartial:     len(r.partial) > 0,
		RawTailWrapped: r.rawTailWrapped,
	}
}

// Reset clears all buffered lines, partial state, raw tail bytes, and counters.
func (r *RingBuffer) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.entries = nil
	r.bytes = 0
	r.lastSeq = 0
	r.totalEntries = 0
	r.droppedEntries = 0
	r.totalBytes = 0
	r.lastByteAt = time.Time{}
	r.resetPartialLocked()
	r.pendingCR = false
	r.rawTailPos = 0
	r.rawTailLen = 0
	r.rawTailWrapped = false
}

func (r *RingBuffer) appendRawTailLocked(data []byte) {
	if len(data) >= RawTailBytes {
		copy(r.rawTail[:], data[len(data)-RawTailBytes:])
		r.rawTailPos = 0
		r.rawTailLen = RawTailBytes
		r.rawTailWrapped = true
		return
	}
	n := len(data)
	space := RawTailBytes - r.rawTailPos
	if n < space {
		copy(r.rawTail[r.rawTailPos:], data)
		r.rawTailPos += n
	} else {
		copy(r.rawTail[r.rawTailPos:], data[:space])
		copy(r.rawTail[:], data[space:])
		r.rawTailPos = n - space
		r.rawTailWrapped = true
	}
	if r.rawTailWrapped {
		r.rawTailLen = RawTailBytes
	} else {
		r.rawTailLen = r.rawTailPos
	}
}

func (r *RingBuffer) emitLineLocked(text string, partial bool, ts time.Time) {
	r.lastSeq++
	r.totalEntries++

	entry := LogEntry{
		Seq:       r.lastSeq,
		Timestamp: ts,
		Text:      text,
		Partial:   partial,
	}
	entryBytes := len(text)

	// Evict oldest entries until adding entry respects both MaxEntries and MaxBytes.
	for len(r.entries) > 0 && (len(r.entries) >= r.maxEntries || r.bytes+entryBytes > r.maxBytes) {
		evicted := r.entries[0]
		r.entries[0] = LogEntry{}
		r.entries = r.entries[1:]
		r.bytes -= len(evicted.Text)
		r.droppedEntries++
	}
	// Periodically shrink backing array after heavy evictions to prevent memory retention.
	if len(r.entries) == 0 && cap(r.entries) > r.maxEntries {
		r.entries = nil
	} else if cap(r.entries) > 64 && len(r.entries)*4 < cap(r.entries) {
		compacted := make([]LogEntry, len(r.entries))
		copy(compacted, r.entries)
		r.entries = compacted
	}

	if entryBytes <= r.maxBytes {
		r.entries = append(r.entries, entry)
		r.bytes += entryBytes
	} else {
		r.droppedEntries++
	}
}

func (r *RingBuffer) resetPartialLocked() {
	r.partial = nil
	r.partialStartedAt = time.Time{}
}
