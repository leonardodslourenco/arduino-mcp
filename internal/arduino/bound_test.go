package arduino

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBoundDetailHeadTail(t *testing.T) {
	t.Run("input within limit is returned unchanged", func(t *testing.T) {
		in := "short error\nline 2"
		got, trunc := boundDetailHeadTail(in, len(in))
		if trunc || got != in {
			t.Fatalf("got (%q, %v), want (%q, false)", got, trunc, in)
		}
	})

	t.Run("preserves head root cause, truncation marker, and tail summary within cap", func(t *testing.T) {
		head := "sketch.ino:10:5: error: 'foo' was not declared in this scope\n"
		mid := strings.Repeat("note: candidate template line padding 0123456789\n", 40)
		tail := "exit status 1: Compilation error: exit status 1\n"
		in := head + mid + tail

		const maxBytes = 512
		got, trunc := boundDetailHeadTail(in, maxBytes)
		if !trunc {
			t.Fatalf("expected truncated=true")
		}
		if len(got) > maxBytes {
			t.Fatalf("len(got) = %d, exceeds maxBytes %d", len(got), maxBytes)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("output is not valid UTF-8")
		}
		if !strings.HasPrefix(got, head) {
			t.Fatalf("head root cause lost: %q", got[:min(len(got), 120)])
		}
		if !strings.HasSuffix(got, tail) {
			t.Fatalf("tail summary lost: %q", got[max(0, len(got)-120):])
		}
		if !strings.Contains(got, "\n... [truncated ") || !strings.Contains(got, " bytes] ...\n") {
			t.Fatalf("expected explicit byte-count truncation marker, got %q", got)
		}

		// Verify marker byte count matches exact omitted bytes.
		start := strings.Index(got, "\n... [truncated ")
		end := strings.Index(got[start:], " bytes] ...\n")
		if start < 0 || end < 0 {
			t.Fatalf("marker delimiters not found in %q", got)
		}
		markerLen := end + len(" bytes] ...\n")
		wantOmitted := len(in) - (len(got) - markerLen)
		wantMarker := fmt.Sprintf("\n... [truncated %d bytes] ...\n", wantOmitted)
		if got[start:start+markerLen] != wantMarker {
			t.Fatalf("marker = %q, want %q", got[start:start+markerLen], wantMarker)
		}
	})

	t.Run("multibyte UTF-8 never splits runes and stays within maxBytes", func(t *testing.T) {
		in := strings.Repeat("é", 400) + "Ω" + strings.Repeat("日", 400)
		for _, maxBytes := range []int{120, 121, 122, 123, 250} {
			got, trunc := boundDetailHeadTail(in, maxBytes)
			if !trunc {
				t.Fatalf("maxBytes=%d: expected truncated=true", maxBytes)
			}
			if len(got) > maxBytes {
				t.Fatalf("maxBytes=%d: len(got)=%d > maxBytes", maxBytes, len(got))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("maxBytes=%d: invalid UTF-8 produced", maxBytes)
			}
		}
	})

	t.Run("tiny maxBytes smaller than marker falls back to UTF-8-safe prefix truncation", func(t *testing.T) {
		in := "áéíóú日本語テスト"
		for _, maxBytes := range []int{0, 1, 2, 3, 5, 10, 20} {
			got, trunc := boundDetailHeadTail(in, maxBytes)
			if !trunc {
				t.Fatalf("maxBytes=%d: expected truncated=true", maxBytes)
			}
			if len(got) > maxBytes {
				t.Fatalf("maxBytes=%d: len(got)=%d > maxBytes", maxBytes, len(got))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("maxBytes=%d: invalid UTF-8 produced: %x", maxBytes, []byte(got))
			}
			if !strings.HasPrefix(in, got) {
				t.Fatalf("maxBytes=%d: expected prefix of input, got %q", maxBytes, got)
			}
		}
	})

	t.Run("newline snapping keeps clean line boundaries when within 25% of budget", func(t *testing.T) {
		var sb strings.Builder
		for i := 0; i < 60; i++ {
			fmt.Fprintf(&sb, "line-%02d: compiler diagnostic message\n", i)
		}
		in := sb.String()
		got, trunc := boundDetailHeadTail(in, 600)
		if !trunc {
			t.Fatalf("expected truncated=true")
		}
		if len(got) > 600 {
			t.Fatalf("len(got)=%d > 600", len(got))
		}
		markerIdx := strings.Index(got, "\n... [truncated ")
		if markerIdx < 0 {
			t.Fatalf("marker missing")
		}
		headPart := got[:markerIdx]
		if !strings.HasSuffix(headPart, "message") {
			t.Fatalf("head did not snap to line boundary: tail of head = %q", headPart[max(0, len(headPart)-30):])
		}
		markerEnd := strings.Index(got[markerIdx:], " bytes] ...\n")
		tailPart := got[markerIdx+markerEnd+len(" bytes] ...\n"):]
		if !strings.HasPrefix(tailPart, "line-") {
			t.Fatalf("tail did not snap to line boundary: head of tail = %q", tailPart[:min(len(tailPart), 30)])
		}
	})
}
