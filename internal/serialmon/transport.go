package serialmon

import (
	"context"
	"fmt"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

const (
	// DefaultReadTimeout is the bounded serial Read timeout used so reader loops
	// can periodically check context cancellation and flush idle partial lines.
	DefaultReadTimeout = 50 * time.Millisecond
	// DefaultBaudRate is the default baud rate when StartRequest.BaudRate is omitted (0).
	DefaultBaudRate = 115200
	// DefaultDataBits is the default serial frame width when OpenConfig.DataBits is omitted (0).
	DefaultDataBits = 8
)

// OpenConfig specifies validated parameters for opening a serial port handle.
type OpenConfig struct {
	Port        string
	BaudRate    int
	DataBits    int
	ReadTimeout time.Duration
}

// Validate validates port syntax and serial parameters, filling safe defaults for
// zero-valued DataBits (8) and ReadTimeout (DefaultReadTimeout).
func (c OpenConfig) Validate() (OpenConfig, error) {
	if err := fsguard.ValidatePort(c.Port); err != nil {
		return OpenConfig{}, err
	}
	if c.BaudRate <= 0 {
		return OpenConfig{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid baud rate %d", c.BaudRate),
			"Provide a positive serial baud rate (e.g., 9600, 74880, 115200, 460800, 921600).",
		)
	}
	if c.DataBits == 0 {
		c.DataBits = DefaultDataBits
	} else if c.DataBits < 5 || c.DataBits > 8 {
		return OpenConfig{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid data bits %d", c.DataBits),
			"Data bits must be between 5 and 8.",
		)
	}
	if c.ReadTimeout < 0 {
		return OpenConfig{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid read timeout %s", c.ReadTimeout),
			"Read timeout must be non-negative.",
		)
	}
	if c.ReadTimeout == 0 {
		c.ReadTimeout = DefaultReadTimeout
	}
	return c, nil
}

// SerialPort is the narrow read/write/control/close abstraction over an open OS serial handle.
type SerialPort interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	SetDTR(dtr bool) error
	SetRTS(rts bool) error
	Close() error
}

// SerialOpener opens exclusive OS serial port handles for monitoring.
type SerialOpener interface {
	Open(ctx context.Context, cfg OpenConfig) (SerialPort, error)
}
