package serialmon

import (
	"bytes"
	"sync"
	"time"
	"unicode/utf8"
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
	Matched         bool       `json:"matched"`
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

// DiagnosticSnapshot captures buffer stats, entries, and raw tail atomically under one lock.
type DiagnosticSnapshot struct {
	Stats          BufferStats
	Entries        []LogEntry
	RawTail        []byte
	RawTailWrapped bool
}

// RingBuffer is a concurrency-safe, memory-bounded line buffer with a fixed 4 KiB raw tail.
type RingBuffer struct {
	mu sync.Mutex

	maxBytes     int
	maxEntries   int
	maxLineBytes int
	idleFlush    time.Duration

	ring           []LogEntry
	head           int
	count          int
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

	notifyCh chan struct{}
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

	rem := data
	for len(rem) > 0 {
		if r.pendingCR {
			r.pendingCR = false
			if rem[0] == '\n' {
				rem = rem[1:]
				continue
			}
		}

		nlIdx := bytes.IndexAny(rem, "\r\n")
		if nlIdx >= 0 {
			seg := rem[:nlIdx]
			delim := rem[nlIdx]
			rem = rem[nlIdx+1:]

			if len(r.partial) == 0 {
				if len(seg) < r.maxLineBytes {
					r.emitLineLocked(string(seg), false, now)
					if delim == '\r' {
						r.pendingCR = true
					}
					continue
				}
				r.partialStartedAt = now
			}
			r.appendPartialWithFlushLocked(seg, now)
			r.emitLineLocked(string(r.partial), false, now)
			r.resetPartialLocked()
			if delim == '\r' {
				r.pendingCR = true
			}
			continue
		}

		// No line terminator in remaining bytes.
		if len(r.partial) == 0 {
			r.partialStartedAt = now
		}
		r.appendPartialWithFlushLocked(rem, now)
		break
	}
}

func (r *RingBuffer) appendPartialWithFlushLocked(chunk []byte, now time.Time) {
	for len(chunk) > 0 {
		space := r.maxLineBytes - len(r.partial)
		if len(chunk) < space {
			r.partial = append(r.partial, chunk...)
			return
		}
		r.partial = append(r.partial, chunk[:space]...)
		chunk = chunk[space:]

		cut := r.safeUTF8CutLocked(r.partial)
		r.emitLineLocked(string(r.partial[:cut]), true, now)
		if cut < len(r.partial) {
			left := copy(r.partial, r.partial[cut:])
			r.partial = r.partial[:left]
			r.partialStartedAt = now
		} else {
			r.resetPartialLocked()
			if len(chunk) > 0 {
				r.partialStartedAt = now
			}
		}
	}
}

// safeUTF8CutLocked backs up at most 3 bytes from the end of a forced MaxLineBytes chunk
// so a multi-byte UTF-8 rune is not split across LogEntry boundaries.
func (r *RingBuffer) safeUTF8CutLocked(buf []byte) int {
	n := len(buf)
	if n < r.maxLineBytes || r.maxLineBytes < 4 {
		return n
	}
	for back := 1; back <= 3 && back < n; back++ {
		idx := n - back
		if utf8.RuneStart(buf[idx]) {
			if !utf8.FullRune(buf[idx:]) {
				return idx
			}
			return n
		}
	}
	return n
}

// FlushIfIdle flushes any buffered partial line if no bytes have arrived for IdleFlush.
func (r *RingBuffer) FlushIfIdle(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flushIfIdleLocked(now)
}

func (r *RingBuffer) flushIfIdleLocked(now time.Time) bool {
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
	return r.readLocked(since, limit)
}

// ReadWithWatch returns entries with Seq > since atomically alongside a broadcast
// channel that closes on the next emitted line, dropped oversized line, Reset, or Notify.
func (r *RingBuffer) ReadWithWatch(since uint64, limit int) (ReadResult, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.readLocked(since, limit), r.watchChLocked()
}

// Notify wakes all goroutines currently waiting on channels returned by ReadWithWatch.
func (r *RingBuffer) Notify() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notifyLocked()
}

func (r *RingBuffer) watchChLocked() <-chan struct{} {
	if r.notifyCh == nil {
		r.notifyCh = make(chan struct{})
	}
	return r.notifyCh
}

func (r *RingBuffer) notifyLocked() {
	if r.notifyCh != nil {
		close(r.notifyCh)
		r.notifyCh = nil
	}
}

func (r *RingBuffer) readLocked(since uint64, limit int) ReadResult {
	res := ReadResult{
		DroppedEntries: r.droppedEntries,
	}

	if r.count == 0 {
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

	oldest := r.ring[r.head].Seq
	res.OldestAvailable = oldest
	if since < oldest-1 {
		res.CursorTruncated = true
	}

	if since >= r.lastSeq {
		res.NextCursor = r.lastSeq
		return res
	}

	// Find first entry with Seq > since.
	startOffset := 0
	if since >= oldest {
		offset := int(since - oldest + 1)
		if offset >= 0 && offset < r.count {
			startOffset = offset
		} else {
			res.NextCursor = r.lastSeq
			return res
		}
	}

	take := r.count - startOffset
	if limit > 0 && limit < take {
		take = limit
	}

	out := make([]LogEntry, take)
	r.copyRangeLocked(out, startOffset, take)
	res.Entries = out
	res.NextCursor = out[take-1].Seq
	return res
}

// RawTail returns a defensive copy of up to the latest RawTailBytes in chronological order.
func (r *RingBuffer) RawTail() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rawTailLocked()
}

func (r *RingBuffer) rawTailLocked() []byte {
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
	return r.snapshotLinesLocked(maxLines)
}

func (r *RingBuffer) snapshotLinesLocked(maxLines int) []LogEntry {
	if r.count == 0 {
		return nil
	}
	startOffset := 0
	take := r.count
	if maxLines > 0 && r.count > maxLines {
		startOffset = r.count - maxLines
		take = maxLines
	}
	out := make([]LogEntry, take)
	r.copyRangeLocked(out, startOffset, take)
	return out
}

// DiagnosticSnapshot flushes any idle partial line and captures stats, entries, and raw tail atomically.
func (r *RingBuffer) DiagnosticSnapshot(now time.Time) DiagnosticSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.flushIfIdleLocked(now)
	return DiagnosticSnapshot{
		Stats:          r.statsLocked(),
		Entries:        r.snapshotLinesLocked(0),
		RawTail:        r.rawTailLocked(),
		RawTailWrapped: r.rawTailWrapped,
	}
}

// Stats returns a consistent snapshot of buffer usage and lifetime counters.
func (r *RingBuffer) Stats() BufferStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statsLocked()
}

func (r *RingBuffer) statsLocked() BufferStats {
	var oldest uint64
	if r.count > 0 {
		oldest = r.ring[r.head].Seq
	} else if r.lastSeq > 0 {
		oldest = r.lastSeq + 1
	}
	return BufferStats{
		Entries:        r.count,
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

	r.ring = nil
	r.head = 0
	r.count = 0
	r.bytes = 0
	r.lastSeq = 0
	r.totalEntries = 0
	r.droppedEntries = 0
	r.totalBytes = 0
	r.lastByteAt = time.Time{}
	r.partial = nil
	r.partialStartedAt = time.Time{}
	r.pendingCR = false
	r.rawTailPos = 0
	r.rawTailLen = 0
	r.rawTailWrapped = false
	r.notifyLocked()
}

func (r *RingBuffer) copyRangeLocked(dst []LogEntry, startOffset, take int) {
	capLen := len(r.ring)
	start := (r.head + startOffset) % capLen
	first := capLen - start
	if first >= take {
		copy(dst, r.ring[start:start+take])
		return
	}
	copy(dst, r.ring[start:])
	copy(dst[first:], r.ring[:take-first])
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
	for r.count > 0 && (r.count >= r.maxEntries || r.bytes+entryBytes > r.maxBytes) {
		evicted := r.ring[r.head]
		r.ring[r.head] = LogEntry{}
		r.head = (r.head + 1) % len(r.ring)
		r.count--
		r.bytes -= len(evicted.Text)
		r.droppedEntries++
	}
	if r.count == 0 {
		r.head = 0
	}

	if entryBytes > r.maxBytes {
		r.droppedEntries++
		r.notifyLocked()
		return
	}

	// Grow backing slice geometrically up to maxEntries so steady state performs zero reallocations.
	if len(r.ring) == 0 {
		initCap := min(r.maxEntries, 64)
		r.ring = make([]LogEntry, initCap)
	} else if r.count == len(r.ring) {
		newCap := min(len(r.ring)*2, r.maxEntries)
		newRing := make([]LogEntry, newCap)
		r.copyRangeLocked(newRing, 0, r.count)
		r.ring = newRing
		r.head = 0
	}

	tail := (r.head + r.count) % len(r.ring)
	r.ring[tail] = entry
	r.count++
	r.bytes += entryBytes
	r.notifyLocked()
}

func (r *RingBuffer) resetPartialLocked() {
	if cap(r.partial) > DefaultMaxLineBytes {
		r.partial = nil
	} else {
		r.partial = r.partial[:0]
	}
	r.partialStartedAt = time.Time{}
}
