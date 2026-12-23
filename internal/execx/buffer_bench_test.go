package execx

import (
	"bytes"
	"testing"
)

func BenchmarkLimitedBuffer_Write4MB(b *testing.B) {
	chunk := bytes.Repeat([]byte("arduino-cli verbose compile output line\n"), 256) // ~10 KiB
	const limit = 4 * 1024 * 1024
	b.ReportAllocs()
	b.SetBytes(limit)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lb := NewLimitedBuffer(limit)
		for written := 0; written < limit; written += len(chunk) {
			if _, err := lb.Write(chunk); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkLimitedBuffer_Bytes(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 4*1024*1024)
	lb := NewLimitedBuffer(len(payload))
	_, _ = lb.Write(payload)
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		data := lb.Bytes()
		if len(data) != len(payload) {
			b.Fatalf("unexpected len %d", len(data))
		}
	}
}

func BenchmarkLimitedBuffer_TakeBytes(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 4*1024*1024)
	lb := NewLimitedBuffer(len(payload))
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Re-seed buffer header directly (no 4 MiB copy) to isolate TakeBytes cost.
		lb.buf = *bytes.NewBuffer(payload)
		data := lb.TakeBytes()
		if len(data) != len(payload) {
			b.Fatalf("unexpected len %d", len(data))
		}
	}
}
