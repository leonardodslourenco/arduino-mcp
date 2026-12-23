package execx_test

import (
	"bytes"
	"sync"
	"testing"

	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
)

func TestLimitedBuffer_ExactAndTruncatedWrites(t *testing.T) {
	buf := execx.NewLimitedBuffer(10)

	n, err := buf.Write([]byte("hello"))
	if err != nil || n != 5 {
		t.Fatalf("Write 1 = (%d, %v), want (5, nil)", n, err)
	}
	if buf.Truncated() {
		t.Fatalf("expected Truncated() == false after 5 bytes")
	}

	n, err = buf.Write([]byte("world"))
	if err != nil || n != 5 {
		t.Fatalf("Write 2 = (%d, %v), want (5, nil)", n, err)
	}
	if buf.Truncated() {
		t.Fatalf("expected Truncated() == false at exact limit 10 bytes")
	}
	if string(buf.Bytes()) != "helloworld" {
		t.Fatalf("Bytes() = %q, want helloworld", string(buf.Bytes()))
	}

	// Excess bytes must be discarded without error so child pipes never block.
	n, err = buf.Write([]byte("EXTRA"))
	if err != nil || n != 5 {
		t.Fatalf("Write 3 = (%d, %v), want (5, nil)", n, err)
	}
	if !buf.Truncated() {
		t.Fatalf("expected Truncated() == true after exceeding limit")
	}
	if string(buf.Bytes()) != "helloworld" {
		t.Fatalf("Bytes() = %q, want helloworld", string(buf.Bytes()))
	}
	if buf.TotalWritten() != 15 {
		t.Fatalf("TotalWritten() = %d, want 15", buf.TotalWritten())
	}
}

func TestLimitedBuffer_PartialSpanWriteAndConcurrency(t *testing.T) {
	buf := execx.NewLimitedBuffer(8)
	n, err := buf.Write([]byte("1234567890"))
	if err != nil || n != 10 {
		t.Fatalf("Write = (%d, %v), want (10, nil)", n, err)
	}
	if !buf.Truncated() || !bytes.Equal(buf.Bytes(), []byte("12345678")) {
		t.Fatalf("got (%q, truncated=%v), want ('12345678', true)", string(buf.Bytes()), buf.Truncated())
	}

	// Concurrent writes remain bounded and race-free.
	cbuf := execx.NewLimitedBuffer(64)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _ = cbuf.Write([]byte("abcd"))
			}
		}()
	}
	wg.Wait()
	if len(cbuf.Bytes()) != 64 || !cbuf.Truncated() || cbuf.TotalWritten() != 640 {
		t.Fatalf("unexpected concurrent result: len=%d truncated=%v total=%d", len(cbuf.Bytes()), cbuf.Truncated(), cbuf.TotalWritten())
	}
}

func TestLimitedBuffer_TakeBytes(t *testing.T) {
	buf := execx.NewLimitedBuffer(16)
	_, _ = buf.Write([]byte("hello world"))
	got := buf.TakeBytes()
	if string(got) != "hello world" {
		t.Fatalf("TakeBytes() = %q, want %q", string(got), "hello world")
	}
	if buf.String() != "" || len(buf.Bytes()) != 0 {
		t.Fatalf("expected buffer reset after TakeBytes(), got %q", buf.String())
	}
	_, _ = buf.Write([]byte("next"))
	if string(buf.TakeBytes()) != "next" {
		t.Fatalf("expected buffer reusable after TakeBytes()")
	}
}
