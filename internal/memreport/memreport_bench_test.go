package memreport

import (
	"bytes"
	"testing"
	"time"
)

type benchClock struct{ t time.Time }

func (c benchClock) Now() time.Time                       { return c.t }
func (c benchClock) After(time.Duration) <-chan time.Time { return nil }

func BenchmarkMemReport_ComputeSections(b *testing.B) {
	rep, err := NewReporter(nil, nil, benchClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}, Config{})
	if err != nil {
		b.Fatal(err)
	}
	req := ComputeRequest{
		FQBN: "esp32:esp32:esp32",
		Sections: []SectionSize{
			{Name: "text", Size: 245760, MaxSize: 1310720},
			{Name: "data", Size: 21504, MaxSize: 327680},
			{Name: "bss", Size: 14336, MaxSize: 327680},
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		snap, err := rep.Compute(req)
		if err != nil {
			b.Fatal(err)
		}
		if snap.Flash.UsedBytes == 0 {
			b.Fatal("expected flash bytes")
		}
	}
}

func BenchmarkMemReport_ComputeRegexFallback4MB(b *testing.B) {
	rep, err := NewReporter(nil, nil, benchClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}, Config{})
	if err != nil {
		b.Fatal(err)
	}
	var buf bytes.Buffer
	line := []byte("Compiling library file /path/to/esp32/core/component/file.cpp.o\n")
	for buf.Len() < 4*1024*1024 {
		buf.Write(line)
	}
	buf.WriteString("Sketch uses 245,760 bytes (18%) of program storage space. Maximum is 1,310,720 bytes.\n")
	buf.WriteString("Global variables use 35,840 bytes (10%) of dynamic memory, leaving 291,840 bytes for local variables. Maximum is 327,680 bytes.\n")
	compilerOut := buf.String()

	req := ComputeRequest{
		FQBN:        "esp32:esp32:esp32",
		CompilerOut: compilerOut,
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(compilerOut)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		snap, err := rep.Compute(req)
		if err != nil {
			b.Fatal(err)
		}
		if snap.Flash.UsedBytes != 245760 || snap.RAM.UsedBytes != 35840 {
			b.Fatalf("unexpected usage: flash=%d ram=%d", snap.Flash.UsedBytes, snap.RAM.UsedBytes)
		}
	}
}
