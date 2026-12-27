package serialmon

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRingBuffer_LinesAndCursors(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	rb := NewRingBuffer(RingBufferConfig{})

	// Empty buffer read.
	res := rb.Read(0, 10)
	if len(res.Entries) != 0 || res.NextCursor != 0 || res.OldestAvailable != 0 || res.CursorTruncated || res.DroppedEntries != 0 {
		t.Fatalf("unexpected empty read result: %+v", res)
	}

	// Split CRLF across appends + normal LF.
	rb.Append([]byte("hello\r"), t0)
	rb.Append([]byte("\nworld\n"), t0.Add(10*time.Millisecond))
	rb.Append([]byte("line3\r\nline4\n"), t0.Add(20*time.Millisecond))

	res = rb.Read(0, 2)
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(res.Entries))
	}
	if res.Entries[0].Seq != 1 || res.Entries[0].Text != "hello" || res.Entries[0].Partial {
		t.Fatalf("unexpected entry 0: %+v", res.Entries[0])
	}
	if res.Entries[1].Seq != 2 || res.Entries[1].Text != "world" || res.Entries[1].Partial {
		t.Fatalf("unexpected entry 1: %+v", res.Entries[1])
	}
	if res.NextCursor != 2 || res.OldestAvailable != 1 || res.CursorTruncated {
		t.Fatalf("unexpected cursors: %+v", res)
	}

	res2 := rb.Read(res.NextCursor, 10)
	if len(res2.Entries) != 2 || res2.Entries[0].Text != "line3" || res2.Entries[1].Text != "line4" {
		t.Fatalf("unexpected second page: %+v", res2)
	}
	if res2.NextCursor != 4 || res2.CursorTruncated {
		t.Fatalf("unexpected second page cursor: %+v", res2)
	}

	// since > lastSeq must clamp NextCursor to lastSeq.
	clamped := rb.Read(99, 10)
	if len(clamped.Entries) != 0 || clamped.NextCursor != 4 || clamped.CursorTruncated {
		t.Fatalf("expected clamped cursor 4, got %+v", clamped)
	}
}

func TestRingBuffer_MaxLineAndIdleFlush(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	rb := NewRingBuffer(RingBufferConfig{
		MaxBytes:     1024,
		MaxEntries:   100,
		MaxLineBytes: 8,
		IdleFlush:    250 * time.Millisecond,
	})

	// Exceeding MaxLineBytes flushes partial chunk immediately.
	rb.Append([]byte("0123456789abc"), t0)
	res := rb.Read(0, 10)
	if len(res.Entries) != 1 || res.Entries[0].Text != "01234567" || !res.Entries[0].Partial {
		t.Fatalf("expected immediate partial flush of 8 bytes, got %+v", res.Entries)
	}

	// Before idle threshold: must NOT flush.
	if rb.FlushIfIdle(t0.Add(249 * time.Millisecond)) {
		t.Fatalf("should not flush before 250ms idle threshold")
	}
	// At idle threshold: must flush remaining "89abc".
	if !rb.FlushIfIdle(t0.Add(250 * time.Millisecond)) {
		t.Fatalf("expected flush at 250ms idle threshold")
	}
	res2 := rb.Read(res.NextCursor, 10)
	if len(res2.Entries) != 1 || res2.Entries[0].Text != "89abc" || !res2.Entries[0].Partial {
		t.Fatalf("expected flushed partial '89abc', got %+v", res2.Entries)
	}

	// Explicit FlushPartial.
	rb.Append([]byte("tail"), t0.Add(300*time.Millisecond))
	if !rb.FlushPartial(t0.Add(305 * time.Millisecond)) {
		t.Fatalf("expected FlushPartial to flush buffered partial line")
	}
	if rb.FlushPartial(t0.Add(310 * time.Millisecond)) {
		t.Fatalf("expected FlushPartial on empty partial to return false")
	}
	res3 := rb.Read(res2.NextCursor, 10)
	if len(res3.Entries) != 1 || res3.Entries[0].Text != "tail" || !res3.Entries[0].Partial {
		t.Fatalf("expected 'tail' partial entry, got %+v", res3.Entries)
	}
}

func TestRingBuffer_EvictionAndTruncation(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	t.Run("MaxEntries eviction", func(t *testing.T) {
		rb := NewRingBuffer(RingBufferConfig{
			MaxBytes:   1024,
			MaxEntries: 3,
		})
		for i := 0; i < 5; i++ {
			rb.Append([]byte("msg\n"), t0.Add(time.Duration(i)*time.Millisecond))
		}
		// Retained seq: 3, 4, 5. Dropped: 2.
		res0 := rb.Read(0, 10)
		if !res0.CursorTruncated || res0.DroppedEntries != 2 || res0.OldestAvailable != 3 || len(res0.Entries) != 3 {
			t.Fatalf("unexpected eviction result for since=0: %+v", res0)
		}
		// Caller already has seq 2 -> wants 3..5 (contiguous, NOT truncated).
		res2 := rb.Read(2, 10)
		if res2.CursorTruncated || res2.OldestAvailable != 3 || len(res2.Entries) != 3 {
			t.Fatalf("expected non-truncated read at since=2, got %+v", res2)
		}
		// Caller at seq 1 missed seq 2 -> truncated.
		res1 := rb.Read(1, 10)
		if !res1.CursorTruncated {
			t.Fatalf("expected truncated read at since=1, got %+v", res1)
		}
	})

	t.Run("MaxBytes eviction and hard clamp", func(t *testing.T) {
		rb := NewRingBuffer(RingBufferConfig{
			MaxBytes:     20,
			MaxEntries:   100,
			MaxLineBytes: 1000, // must clamp to MaxBytes (20)
		})
		rb.Append([]byte("1234567890\n"), t0) // 10 bytes
		rb.Append([]byte("abcdefghij\n"), t0) // 10 bytes (total 20)
		rb.Append([]byte("klmnopqrst\n"), t0) // 10 bytes -> evicts first
		stats := rb.Stats()
		if stats.Bytes > 20 || stats.DroppedEntries != 1 || stats.Entries != 2 {
			t.Fatalf("unexpected byte-eviction stats: %+v", stats)
		}

		// Oversized MaxBytes must clamp to HardMaxBytes.
		huge := NewRingBuffer(RingBufferConfig{MaxBytes: HardMaxBytes * 10})
		if huge.maxBytes != HardMaxBytes {
			t.Fatalf("expected maxBytes clamped to %d, got %d", HardMaxBytes, huge.maxBytes)
		}
		if huge.maxLineBytes > DefaultMaxLineBytes {
			// DefaultMaxLineBytes is expected when unset.
			t.Fatalf("expected default maxLineBytes <= %d, got %d", DefaultMaxLineBytes, huge.maxLineBytes)
		}
	})

	t.Run("empty after eviction cursor math", func(t *testing.T) {
		rb := NewRingBuffer(RingBufferConfig{MaxBytes: 10, MaxEntries: 10, MaxLineBytes: 10})
		rb.Append([]byte("12345\n"), t0)
		// Force eviction state manually to test defensive invariant.
		rb.mu.Lock()
		rb.head = 0
		rb.count = 0
		rb.bytes = 0
		rb.droppedEntries = 1
		rb.mu.Unlock()

		res := rb.Read(0, 10)
		if !res.CursorTruncated || res.OldestAvailable != 2 || res.NextCursor != 1 {
			t.Fatalf("unexpected empty-after-eviction result for since=0: %+v", res)
		}
		resUpToDate := rb.Read(1, 10)
		if resUpToDate.CursorTruncated || resUpToDate.NextCursor != 1 {
			t.Fatalf("unexpected empty-after-eviction result for since=1: %+v", resUpToDate)
		}
		resBeyond := rb.Read(5, 10)
		if resBeyond.CursorTruncated || resBeyond.NextCursor != 1 {
			t.Fatalf("unexpected empty-after-eviction clamped result: %+v", resBeyond)
		}
	})
}

func TestRingBuffer_RawTailWrap(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	rb := NewRingBuffer(RingBufferConfig{})

	rb.Append([]byte("abc"), t0)
	if rb.RawTailWrapped() {
		t.Fatalf("expected RawTailWrapped=false before 4 KiB")
	}
	if !bytes.Equal(rb.RawTail(), []byte("abc")) {
		t.Fatalf("unexpected raw tail: %q", rb.RawTail())
	}

	// Append enough bytes to wrap RawTailBytes (4096).
	payload := bytes.Repeat([]byte("A"), RawTailBytes)
	payload = append(payload, []byte("END")...)
	rb.Append(payload, t0.Add(time.Millisecond))

	if !rb.RawTailWrapped() {
		t.Fatalf("expected RawTailWrapped=true after exceeding 4 KiB")
	}
	tail := rb.RawTail()
	if len(tail) != RawTailBytes {
		t.Fatalf("expected raw tail length %d, got %d", RawTailBytes, len(tail))
	}
	if !bytes.HasSuffix(tail, []byte("END")) {
		t.Fatalf("expected raw tail suffix 'END', got %q", tail[len(tail)-10:])
	}
	// Verify returned slice is a copy.
	tail[0] = 'Z'
	if rb.RawTail()[0] == 'Z' {
		t.Fatalf("RawTail must return a defensive copy")
	}
}

func TestRingBuffer_ConcurrentAppendAndRead(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	rb := NewRingBuffer(RingBufferConfig{MaxBytes: 4096, MaxEntries: 128})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			rb.Append([]byte(strings.Repeat("x", 16)+"\n"), t0.Add(time.Duration(i)*time.Microsecond))
			if i%50 == 0 {
				rb.FlushIfIdle(t0.Add(time.Second))
			}
		}
	}()
	go func() {
		defer wg.Done()
		var cursor uint64
		for i := 0; i < 500; i++ {
			res := rb.Read(cursor, 20)
			cursor = res.NextCursor
			_ = rb.RawTail()
			_ = rb.SnapshotLines(10)
			_ = rb.Stats()
		}
	}()
	wg.Wait()

	if rb.Stats().TotalEntries == 0 {
		t.Fatalf("expected entries after concurrent appends")
	}
}

func TestRingBuffer_Read_LimitOverflow(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	rb := NewRingBuffer(RingBufferConfig{})
	rb.Append([]byte("one\ntwo\nthree\nfour\n"), t0)

	// since=1 sets startIdx=1 (>0), so startIdx+math.MaxInt would overflow signed int.
	res := rb.Read(1, math.MaxInt)
	if len(res.Entries) != 3 {
		t.Fatalf("expected 3 entries, got %d: %+v", len(res.Entries), res.Entries)
	}
	if res.Entries[0].Seq != 2 || res.Entries[0].Text != "two" {
		t.Fatalf("unexpected first entry: %+v", res.Entries[0])
	}
	if res.Entries[2].Seq != 4 || res.Entries[2].Text != "four" || res.NextCursor != 4 {
		t.Fatalf("unexpected last entry or cursor: %+v", res)
	}
}

func TestRingBuffer_UTF8SplitGuardAndDiagnosticSnapshot(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	rb := NewRingBuffer(RingBufferConfig{
		MaxBytes:     1024,
		MaxEntries:   64,
		MaxLineBytes: 8,
		IdleFlush:    100 * time.Millisecond,
	})

	// "1234567" (7 bytes) + "é" (0xC3 0xA9, 2 bytes) straddles MaxLineBytes=8.
	rb.Append([]byte("1234567é\n"), t0)
	res := rb.Read(0, 10)
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %+v", res.Entries)
	}
	if !utf8.ValidString(res.Entries[0].Text) || res.Entries[0].Text != "1234567" || !res.Entries[0].Partial {
		t.Fatalf("first entry split UTF-8 rune or wrong text: %+v", res.Entries[0])
	}
	if !utf8.ValidString(res.Entries[1].Text) || res.Entries[1].Text != "é" || res.Entries[1].Partial {
		t.Fatalf("second entry wrong text: %+v", res.Entries[1])
	}

	// DiagnosticSnapshot flushes idle partial and captures consistent state under one lock.
	rb.Append([]byte("idle"), t0.Add(time.Second))
	snap := rb.DiagnosticSnapshot(t0.Add(2 * time.Second))
	if len(snap.Entries) != 3 || snap.Entries[2].Text != "idle" || snap.Stats.Entries != 3 {
		t.Fatalf("unexpected DiagnosticSnapshot: %+v", snap)
	}
	if !bytes.Contains(snap.RawTail, []byte("idle")) {
		t.Fatalf("expected RawTail to contain 'idle', got %q", snap.RawTail)
	}
}

func TestRingBuffer_ReadWithWatchAndNotify(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	rb := NewRingBuffer(RingBufferConfig{
		MaxBytes:     16,
		MaxEntries:   16,
		MaxLineBytes: 16,
		IdleFlush:    50 * time.Millisecond,
	})

	assertClosed := func(name string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatalf("%s: expected watch channel to close", name)
		}
	}
	assertOpen := func(name string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
			t.Fatalf("%s: expected watch channel to remain open", name)
		default:
		}
	}

	// Zero-lost-wakeup: obtain watchCh atomically before Append.
	res, w1 := rb.ReadWithWatch(0, 10)
	resB, w2 := rb.ReadWithWatch(0, 10)
	if len(res.Entries) != 0 || len(resB.Entries) != 0 {
		t.Fatalf("expected empty initial read")
	}
	assertOpen("before Append", w1)
	rb.Append([]byte("hi\n"), t0)
	assertClosed("Append waiter 1", w1)
	assertClosed("Append waiter 2", w2)

	// FlushIfIdle wakes watcher.
	_, wIdle := rb.ReadWithWatch(1, 10)
	rb.Append([]byte("part"), t0.Add(10*time.Millisecond))
	assertOpen("partial before idle", wIdle)
	if !rb.FlushIfIdle(t0.Add(60 * time.Millisecond)) {
		t.Fatalf("expected FlushIfIdle to flush")
	}
	assertClosed("FlushIfIdle", wIdle)

	// FlushPartial wakes watcher.
	_, wPart := rb.ReadWithWatch(2, 10)
	rb.Append([]byte("tail"), t0.Add(70*time.Millisecond))
	assertOpen("partial before FlushPartial", wPart)
	if !rb.FlushPartial(t0.Add(75 * time.Millisecond)) {
		t.Fatalf("expected FlushPartial to flush")
	}
	assertClosed("FlushPartial", wPart)

	// Oversized-entry drop wakes watcher.
	rbBig := NewRingBuffer(RingBufferConfig{MaxBytes: 4, MaxEntries: 8, MaxLineBytes: 4})
	_, wDrop := rbBig.ReadWithWatch(0, 10)
	rbBig.mu.Lock()
	rbBig.emitLineLocked("12345", false, t0)
	rbBig.mu.Unlock()
	assertClosed("oversized drop", wDrop)
	if rbBig.Stats().DroppedEntries != 1 {
		t.Fatalf("expected DroppedEntries=1, got %d", rbBig.Stats().DroppedEntries)
	}

	// Reset wakes watcher.
	_, wReset := rb.ReadWithWatch(3, 10)
	assertOpen("before Reset", wReset)
	rb.Reset()
	assertClosed("Reset", wReset)

	// Explicit Notify wakes watcher.
	_, wNotify := rb.ReadWithWatch(0, 10)
	assertOpen("before Notify", wNotify)
	rb.Notify()
	assertClosed("Notify", wNotify)
}

func TestRingBuffer_MatchedJSONSerialization(t *testing.T) {
	rawFalse, err := json.Marshal(ReadResult{Matched: false})
	if err != nil {
		t.Fatalf("marshal false: %v", err)
	}
	if !strings.Contains(string(rawFalse), `"matched":false`) {
		t.Fatalf("expected explicit \"matched\":false in JSON, got %s", rawFalse)
	}
	rawTrue, err := json.Marshal(ReadResult{Matched: true})
	if err != nil {
		t.Fatalf("marshal true: %v", err)
	}
	if !strings.Contains(string(rawTrue), `"matched":true`) {
		t.Fatalf("expected \"matched\":true in JSON, got %s", rawTrue)
	}
}
