package serialmon

import (
	"context"
	"sync"

	"go.bug.st/serial"
)

// RealSerialOpener implements SerialOpener using go.bug.st/serial.
type RealSerialOpener struct{}

// NewRealSerialOpener returns a production SerialOpener backed by go.bug.st/serial.
func NewRealSerialOpener() *RealSerialOpener {
	return &RealSerialOpener{}
}

// Open validates cfg, opens the serial port handle with go.bug.st/serial, configures
// the bounded read timeout, and wraps errors with ClassifyPortError.
func (o *RealSerialOpener) Open(ctx context.Context, cfg OpenConfig) (SerialPort, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	valid, err := cfg.Validate()
	if err != nil {
		return nil, err
	}

	mode := &serial.Mode{
		BaudRate: valid.BaudRate,
		DataBits: valid.DataBits,
	}
	port, err := serial.Open(valid.Port, mode)
	if err != nil {
		return nil, ClassifyPortError(valid.Port, err)
	}
	if err := port.SetReadTimeout(valid.ReadTimeout); err != nil {
		_ = port.Close()
		return nil, ClassifyPortError(valid.Port, err)
	}
	return &realSerialPort{port: port}, nil
}

type realSerialPort struct {
	port      serial.Port
	closeOnce sync.Once
	closeErr  error
}

func (p *realSerialPort) Read(buf []byte) (int, error) {
	return p.port.Read(buf)
}

func (p *realSerialPort) Write(buf []byte) (int, error) {
	return p.port.Write(buf)
}

func (p *realSerialPort) SetDTR(dtr bool) error {
	return p.port.SetDTR(dtr)
}

func (p *realSerialPort) SetRTS(rts bool) error {
	return p.port.SetRTS(rts)
}

func (p *realSerialPort) Close() error {
	p.closeOnce.Do(func() {
		p.closeErr = p.port.Close()
	})
	return p.closeErr
}
