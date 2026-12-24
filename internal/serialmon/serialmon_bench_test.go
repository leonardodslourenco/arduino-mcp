package serialmon

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

func BenchmarkRingBuffer_AppendFlood(b *testing.B) {
	buf := NewRingBuffer(RingBufferConfig{
		MaxBytes:     DefaultMaxBytes,
		MaxEntries:   DefaultMaxEntries,
		MaxLineBytes: DefaultMaxLineBytes,
	})
	chunk := bytes.Repeat([]byte("[12345] I sensor: temp=23.4C humidity=58.1% status=OK\r\n"), 16)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// Pre-fill ring buffer so every iteration exercises steady-state eviction.
	for i := 0; i < 300; i++ {
		buf.Append(chunk, now)
	}

	b.ReportAllocs()
	b.SetBytes(int64(len(chunk)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Append(chunk, now)
	}
}

func BenchmarkRingBuffer_AppendPartialChunks(b *testing.B) {
	buf := NewRingBuffer(RingBufferConfig{
		MaxBytes:     DefaultMaxBytes,
		MaxEntries:   DefaultMaxEntries,
		MaxLineBytes: DefaultMaxLineBytes,
	})
	c1 := []byte("[12345] I wifi: connecting to ")
	c2 := []byte("lab-network channel=6 rssi=-54 ")
	c3 := []byte("attempt=2 status=pending\r\n")
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	b.ReportAllocs()
	b.SetBytes(int64(len(c1) + len(c2) + len(c3)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Append(c1, now)
		buf.Append(c2, now)
		buf.Append(c3, now)
	}
}

func BenchmarkRingBuffer_ReadIncremental(b *testing.B) {
	buf := NewRingBuffer(RingBufferConfig{
		MaxBytes:     DefaultMaxBytes,
		MaxEntries:   DefaultMaxEntries,
		MaxLineBytes: DefaultMaxLineBytes,
	})
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	line := []byte("[12345] I sensor: reading=42\n")
	for i := 0; i < DefaultMaxEntries; i++ {
		buf.Append(line, now)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		since := uint64(i % (DefaultMaxEntries - 64))
		res := buf.Read(since, 64)
		if len(res.Entries) == 0 {
			b.Fatal("expected entries")
		}
	}
}

func BenchmarkAnalyze_4096Entries(b *testing.B) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	entries := make([]LogEntry, DefaultMaxEntries)
	for i := range entries {
		text := fmt.Sprintf("[%06d] I app: loop iteration %d heap=214560 rssi=-62", i, i)
		if i%1024 == 0 {
			text = "ESP-ROM:esp32s3-20210327"
		}
		entries[i] = LogEntry{
			Seq:       uint64(i + 1),
			Timestamp: now.Add(-time.Duration(DefaultMaxEntries-i) * time.Millisecond),
			Text:      text,
		}
	}
	raw := bytes.Repeat([]byte("I (1234) sensor: ok temp=25.1C\r\n"), 128)
	input := AnalysisInput{
		Now:              now,
		PortState:        domain.PortStateMonitoring,
		ConfiguredBaud:   115200,
		MonitorStartedAt: now.Add(-time.Minute),
		LastByteAt:       now,
		TotalBytes:       uint64(len(raw)),
		Entries:          entries,
		RawTail:          raw,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rep := Analyze("COM5", HeuristicsConfig{}, input)
		if rep.Port == "" {
			b.Fatal("empty port")
		}
	}
}

func BenchmarkAnalyzeWrongBaud_CleanASCII(b *testing.B) {
	raw := bytes.Repeat([]byte("I (4201) main: telemetry payload voltage=3.31V current=124mA\r\n"), 64)
	if len(raw) > RawTailBytes {
		raw = raw[:RawTailBytes]
	}
	cfg := NormalizeHeuristicsConfig(HeuristicsConfig{})
	input := AnalysisInput{
		ConfiguredBaud: 115200,
		RawTail:        raw,
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rep := analyzeWrongBaud(cfg, input)
		if rep.Detected {
			b.Fatal("unexpected wrong baud detection")
		}
	}
}

func BenchmarkCoordinator_ListStatesUnderFlood(b *testing.B) {
	opener := newFakeSerialOpener()
	coord := NewPortCoordinator(opener)
	ctx := context.Background()
	for i := 1; i <= 4; i++ {
		port := fmt.Sprintf("COM%d", i)
		if _, err := coord.StartMonitor(ctx, StartRequest{Port: port, BaudRate: 115200}); err != nil {
			b.Fatal(err)
		}
	}
	defer func() {
		_ = coord.CloseAll(context.Background())
	}()

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		chunk := bytes.Repeat([]byte("[123] I flood: payload=abcdef0123456789\n"), 8)
		now := time.Now()
		for {
			select {
			case <-stop:
				return
			default:
				for i := 1; i <= 4; i++ {
					port := fmt.Sprintf("COM%d", i)
					coord.mu.Lock()
					s := coord.sessions[port]
					coord.mu.Unlock()
					if s != nil {
						s.mu.Lock()
						buf := s.buf
						s.mu.Unlock()
						if buf != nil {
							buf.Append(chunk, now)
						}
					}
				}
			}
		}
	}()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		states := coord.ListStates()
		if len(states) != 4 {
			b.Fatalf("expected 4 states, got %d", len(states))
		}
	}
	b.StopTimer()
	close(stop)
	<-done
}
