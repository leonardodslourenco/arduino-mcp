package domain

import "time"

// Arch identifies the target microcontroller architecture family.
type Arch string

const (
	ArchESP32Xtensa   Arch = "esp32_xtensa"
	ArchESP32RISCV    Arch = "esp32_riscv"
	ArchESP8266Xtensa Arch = "esp8266_xtensa"
	ArchAVR           Arch = "avr"
	ArchUnknown       Arch = "unknown"
)

// PortState represents the exclusive ownership state of a serial port.
type PortState string

const (
	PortStateClosed     PortState = "closed"
	PortStateMonitoring PortState = "monitoring"
	PortStateReleasing  PortState = "releasing"
	PortStateUploading  PortState = "uploading"
)

// Clock abstracts wall-clock time and timers for deterministic testing.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// RealClock implements Clock using the Go standard library time package.
type RealClock struct{}

// Now returns the current local time.
func (RealClock) Now() time.Time {
	return time.Now()
}

// After waits for the duration to elapse and then sends the current time on the returned channel.
func (RealClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}
