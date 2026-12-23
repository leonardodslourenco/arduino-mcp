package domain_test

import (
	"testing"
	"time"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

func TestDomainTypesAndRealClock(t *testing.T) {
	arches := map[domain.Arch]string{
		domain.ArchESP32Xtensa:   "esp32_xtensa",
		domain.ArchESP32RISCV:    "esp32_riscv",
		domain.ArchESP8266Xtensa: "esp8266_xtensa",
		domain.ArchAVR:           "avr",
		domain.ArchUnknown:       "unknown",
	}
	for got, want := range arches {
		if string(got) != want {
			t.Errorf("arch mismatch: got %q, want %q", got, want)
		}
	}

	states := map[domain.PortState]string{
		domain.PortStateClosed:     "closed",
		domain.PortStateMonitoring: "monitoring",
		domain.PortStateReleasing:  "releasing",
		domain.PortStateUploading:  "uploading",
	}
	for got, want := range states {
		if string(got) != want {
			t.Errorf("port state mismatch: got %q, want %q", got, want)
		}
	}

	var clk domain.Clock = domain.RealClock{}
	before := time.Now()
	now := clk.Now()
	after := time.Now()
	if now.Before(before.Add(-time.Second)) || now.After(after.Add(time.Second)) {
		t.Fatalf("RealClock.Now() out of expected bounds: %v", now)
	}

	select {
	case <-clk.After(5 * time.Millisecond):
	case <-time.After(1 * time.Second):
		t.Fatalf("RealClock.After did not fire in time")
	}
}
