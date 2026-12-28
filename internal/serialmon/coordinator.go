package serialmon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

const (
	defaultWindowsReleaseGrace = 300 * time.Millisecond
	defaultUnixReleaseGrace    = 50 * time.Millisecond
	defaultReaderWaitTimeout   = 2 * time.Second
	defaultPostResetSettle     = 300 * time.Millisecond
	maxClosedSessions          = 64

	// MaxWriteBytes is the maximum wire payload size (including line ending) allowed per WriteMonitor call.
	MaxWriteBytes = 4096

	// Supported serial write line endings.
	LineEndingLF   = "lf"
	LineEndingCRLF = "crlf"
	LineEndingCR   = "cr"
	LineEndingNone = "none"

	// Supported modem reset modes.
	ResetModeESP32 = "esp32"
	ResetModeDTR   = "dtr"
	ResetModeRTS   = "rts"

	// Reset pulse bounds in milliseconds.
	MinResetPulseMS     = 10
	MaxResetPulseMS     = 1000
	DefaultResetPulseMS = 100

	// Long-poll read bounds.
	MaxWaitMS          = 5000
	MaxUntilPatternLen = 256
)

var defaultResumeBackoff = []time.Duration{
	250 * time.Millisecond,
	500 * time.Millisecond,
	1000 * time.Millisecond,
}

// CoordinatorOption configures a PortCoordinator.
type CoordinatorOption func(*PortCoordinator)

// WithClock overrides the clock used for timestamps, idle flushes, and sleeps.
func WithClock(clock domain.Clock) CoordinatorOption {
	return func(c *PortCoordinator) {
		if clock != nil {
			c.clock = clock
		}
	}
}

// WithLogger sets the structured logger (defaults to slog.DiscardHandler).
func WithLogger(logger *slog.Logger) CoordinatorOption {
	return func(c *PortCoordinator) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// WithBufferConfig sets the per-port RingBuffer limits.
func WithBufferConfig(cfg RingBufferConfig) CoordinatorOption {
	return func(c *PortCoordinator) {
		c.bufCfg = NormalizeRingBufferConfig(cfg)
	}
}

// WithHeuristicsConfig sets thresholds for Diagnose analysis.
func WithHeuristicsConfig(cfg HeuristicsConfig) CoordinatorOption {
	return func(c *PortCoordinator) {
		c.heuristicsCfg = NormalizeHeuristicsConfig(cfg)
	}
}

// WithReleaseGrace configures the OS handle-release settle delay between closing
// the monitor handle and running an upload.
func WithReleaseGrace(d time.Duration) CoordinatorOption {
	return func(c *PortCoordinator) {
		if d >= 0 {
			c.releaseGrace = d
		}
	}
}

// WithReaderWaitTimeout configures the maximum time to wait for a reader goroutine to exit.
func WithReaderWaitTimeout(d time.Duration) CoordinatorOption {
	return func(c *PortCoordinator) {
		if d > 0 {
			c.readerWaitTimeout = d
		}
	}
}

// WithPostResetSettle configures the delay after a successful upload before reopening the monitor.
func WithPostResetSettle(d time.Duration) CoordinatorOption {
	return func(c *PortCoordinator) {
		if d >= 0 {
			c.postResetSettle = d
		}
	}
}

// WithResumeBackoff configures retry delays when reopening the serial monitor after upload.
func WithResumeBackoff(delays []time.Duration) CoordinatorOption {
	return func(c *PortCoordinator) {
		if len(delays) > 0 {
			cp := make([]time.Duration, len(delays))
			copy(cp, delays)
			c.resumeBackoff = cp
		}
	}
}

// StartRequest specifies parameters for starting a serial monitor session.
type StartRequest struct {
	Port     string `json:"port"`
	BaudRate int    `json:"baud_rate"`
	DataBits int    `json:"data_bits,omitempty"`
}

// ReadRequest specifies parameters for reading buffered lines from a monitored port.
type ReadRequest struct {
	Port         string `json:"port"`
	Since        uint64 `json:"since,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	WaitMS       int    `json:"wait_ms,omitempty"`
	UntilPattern string `json:"until_pattern,omitempty"`
}

// WriteRequest specifies parameters for writing data to an actively monitored serial port.
type WriteRequest struct {
	Port       string `json:"port"`
	Data       string `json:"data"`
	LineEnding string `json:"line_ending,omitempty"`
}

// WriteResult summarizes a completed or partial serial write.
type WriteResult struct {
	Port         string `json:"port"`
	BytesWritten int    `json:"bytes_written"`
	LineEnding   string `json:"line_ending"`
}

// ResetRequest specifies parameters for pulsing DTR/RTS modem control lines.
type ResetRequest struct {
	Port    string `json:"port"`
	Mode    string `json:"mode,omitempty"`
	PulseMS int    `json:"pulse_ms,omitempty"`
}

// ResetResult summarizes a completed modem reset sequence.
type ResetResult struct {
	Port    string `json:"port"`
	Mode    string `json:"mode"`
	PulseMS int    `json:"pulse_ms"`
}

// PortStatus describes the current FSM ownership state and buffer stats of a port.
type PortStatus struct {
	Port             string           `json:"port"`
	NormalizedKey    string           `json:"normalized_key"`
	State            domain.PortState `json:"state"`
	BaudRate         int              `json:"baud_rate,omitempty"`
	MonitorStartedAt time.Time        `json:"monitor_started_at,omitempty"`
	LastError        string           `json:"last_error,omitempty"`
	Buffer           BufferStats      `json:"buffer"`
}

// UploadLockRequest specifies parameters for PortCoordinator.WithUploadLock.
type UploadLockRequest struct {
	Port          string `json:"port"`
	ResumeMonitor bool   `json:"resume_monitor"`
}

// UploadOutcome carries optional metadata returned by the upload callback.
type UploadOutcome struct {
	UpdatedUploadPort string `json:"updated_upload_port,omitempty"`
}

// UploadLockResult summarizes the upload lock transition and post-upload monitor resume.
type UploadLockResult struct {
	Port          string           `json:"port"`
	WasMonitoring bool             `json:"was_monitoring"`
	Resumed       bool             `json:"resumed"`
	ResumedPort   string           `json:"resumed_port,omitempty"`
	FinalState    domain.PortState `json:"final_state"`
	ResumeWarning string           `json:"resume_warning,omitempty"`
	Outcome       UploadOutcome    `json:"outcome,omitempty"`
}

type portSession struct {
	writeMu sync.Mutex

	mu               sync.Mutex
	key              string
	rawPort          string
	retired          bool
	lastUsedSeq      uint64
	state            domain.PortState
	baudRate         int
	dataBits         int
	monitorStartedAt time.Time
	lastErr          error
	buf              *RingBuffer

	port       SerialPort
	sessionCtx context.Context
	cancel     context.CancelFunc
	readerDone chan struct{}
}

// PortCoordinator enforces exclusive per-port serial ownership via an explicit FSM:
// closed -> monitoring -> releasing -> uploading -> monitoring (or closed).
//
// Lock ordering invariant: ALWAYS acquire s.writeMu -> c.mu -> s.mu.
// NEVER acquire s.writeMu while holding c.mu or s.mu.
// No mutex is ever held across blocking I/O (Open, Read, Write, SetDTR, SetRTS, Close, <-readerDone, sleepCtx, or fn).
// CloseAll, StopMonitor, and WithUploadLock MUST NOT acquire s.writeMu; they cancel sessionCtx and close port.
type PortCoordinator struct {
	opener            SerialOpener
	clock             domain.Clock
	logger            *slog.Logger
	bufCfg            RingBufferConfig
	heuristicsCfg     HeuristicsConfig
	releaseGrace      time.Duration
	readerWaitTimeout time.Duration
	postResetSettle   time.Duration
	resumeBackoff     []time.Duration

	mu            sync.Mutex
	closing       bool
	sessionUseSeq uint64
	sessions      map[string]*portSession
}

// NewPortCoordinator constructs a PortCoordinator using opener and optional settings.
func NewPortCoordinator(opener SerialOpener, opts ...CoordinatorOption) *PortCoordinator {
	grace := defaultUnixReleaseGrace
	if runtime.GOOS == "windows" {
		grace = defaultWindowsReleaseGrace
	}
	backoff := make([]time.Duration, len(defaultResumeBackoff))
	copy(backoff, defaultResumeBackoff)

	c := &PortCoordinator{
		opener:            opener,
		clock:             domain.RealClock{},
		logger:            slog.New(slog.DiscardHandler),
		bufCfg:            NormalizeRingBufferConfig(RingBufferConfig{}),
		heuristicsCfg:     NormalizeHeuristicsConfig(HeuristicsConfig{}),
		releaseGrace:      grace,
		readerWaitTimeout: defaultReaderWaitTimeout,
		postResetSettle:   defaultPostResetSettle,
		resumeBackoff:     backoff,
		sessions:          make(map[string]*portSession),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// StartMonitor transitions a closed port to monitoring and launches its reader goroutine.
func (c *PortCoordinator) StartMonitor(ctx context.Context, req StartRequest) (PortStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.opener == nil {
		return PortStatus{}, domain.NewError(domain.ErrInternal, "serial opener is not configured", "")
	}
	key, err := fsguard.NormalizePortKey(req.Port)
	if err != nil {
		return PortStatus{}, err
	}
	baud := req.BaudRate
	if baud == 0 {
		baud = DefaultBaudRate
	}
	openCfg, err := (OpenConfig{
		Port:        req.Port,
		BaudRate:    baud,
		DataBits:    req.DataBits,
		ReadTimeout: DefaultReadTimeout,
	}).Validate()
	if err != nil {
		return PortStatus{}, err
	}

	var s *portSession
	var sessionCtx context.Context
	var cancel context.CancelFunc
	var readerDone chan struct{}

	for {
		c.mu.Lock()
		if c.closing {
			c.mu.Unlock()
			return PortStatus{}, domain.NewError(
				domain.ErrPortBusyInState,
				"serial coordinator is shutting down",
				"Restart the server before opening new serial monitors.",
			)
		}
		s = c.sessions[key]
		if s == nil {
			c.evictClosedSessionsLocked(key)
			s = &portSession{
				key:     key,
				rawPort: openCfg.Port,
				state:   domain.PortStateClosed,
			}
			c.sessions[key] = s
		}
		c.sessionUseSeq++
		useSeq := c.sessionUseSeq
		s.mu.Lock()
		c.mu.Unlock()

		if s.retired {
			s.mu.Unlock()
			continue
		}
		if s.state != domain.PortStateClosed {
			state := s.state
			s.mu.Unlock()
			return PortStatus{}, portBusyError(openCfg.Port, state, "start monitor")
		}

		sessionCtx, cancel = context.WithCancel(context.Background())
		readerDone = make(chan struct{})

		s.rawPort = openCfg.Port
		s.state = domain.PortStateMonitoring
		s.baudRate = openCfg.BaudRate
		s.dataBits = openCfg.DataBits
		s.monitorStartedAt = c.clock.Now()
		s.lastErr = nil
		s.lastUsedSeq = useSeq
		s.sessionCtx = sessionCtx
		s.cancel = cancel
		s.readerDone = readerDone
		s.port = nil
		s.mu.Unlock()
		break
	}

	openCompleted := false
	defer func() {
		if openCompleted {
			return
		}
		// Never swallow panics from opener.Open; reset session state back to closed cleanly.
		cancel()
		close(readerDone)
		s.mu.Lock()
		if !s.retired && s.readerDone == readerDone {
			s.state = domain.PortStateClosed
			s.sessionCtx = nil
			s.cancel = nil
			s.readerDone = nil
			s.port = nil
			s.lastErr = domain.NewError(domain.ErrInternal, "serial monitor open aborted unexpectedly (panic)", "")
		}
		s.mu.Unlock()
	}()

	// Tie open cancellation to both caller ctx and sessionCtx (so StopMonitor/CloseAll can abort).
	openCtx, stopOpenCancel := context.WithCancel(ctx)
	stopWatcher := context.AfterFunc(sessionCtx, stopOpenCancel)
	port, openErr := c.opener.Open(openCtx, openCfg)
	stopWatcher()
	stopOpenCancel()

	if openErr != nil {
		classified := ClassifyPortError(openCfg.Port, openErr)
		cancel()
		close(readerDone)
		s.mu.Lock()
		if !s.retired && s.readerDone == readerDone {
			s.state = domain.PortStateClosed
			s.sessionCtx = nil
			s.cancel = nil
			s.readerDone = nil
			s.port = nil
			s.lastErr = classified
		}
		s.mu.Unlock()
		openCompleted = true
		return PortStatus{}, classified
	}

	// Verify session was not stopped or retired while Open was in flight.
	s.mu.Lock()
	if s.retired || sessionCtx.Err() != nil || s.state != domain.PortStateMonitoring || s.readerDone != readerDone {
		if !s.retired && s.readerDone == readerDone {
			s.state = domain.PortStateClosed
			s.sessionCtx = nil
			s.cancel = nil
			s.readerDone = nil
			s.port = nil
		}
		s.mu.Unlock()
		cancel()
		_ = port.Close()
		close(readerDone)
		openCompleted = true
		return PortStatus{}, context.Canceled
	}
	buf := NewRingBuffer(c.bufCfg)
	s.buf = buf
	s.port = port
	s.monitorStartedAt = c.clock.Now()
	st := statusSnapshotLocked(s)
	s.mu.Unlock()
	openCompleted = true

	st.Buffer = flushAndStats(buf, c.clock.Now())
	go c.readLoop(s, sessionCtx, port, buf, openCfg.Port, readerDone)
	return st, nil
}

// WriteMonitor validates and writes data (with line ending) to an actively monitored port.
// Concurrent writes on the same port are serialized via s.writeMu without blocking StopMonitor/CloseAll.
func (c *PortCoordinator) WriteMonitor(ctx context.Context, req WriteRequest) (WriteResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	key, err := fsguard.NormalizePortKey(req.Port)
	if err != nil {
		return WriteResult{}, err
	}
	lineEnding, suffix, err := normalizeLineEnding(req.LineEnding)
	if err != nil {
		return WriteResult{}, err
	}
	wire := []byte(req.Data + suffix)
	if len(wire) == 0 {
		return WriteResult{}, domain.NewError(
			domain.ErrValidation,
			"write payload is empty",
			"Provide non-empty data or a line ending (lf, crlf, cr).",
		)
	}
	if len(wire) > MaxWriteBytes {
		return WriteResult{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("write payload exceeds maximum size (%d > %d bytes)", len(wire), MaxWriteBytes),
			"Split the payload into chunks of at most 4096 wire bytes including line ending.",
		)
	}

	if err := ctx.Err(); err != nil {
		return WriteResult{}, err
	}

	s, port, sessionCtx, rawPort, err := c.acquireActivePortForWrite(key, req.Port, "write")
	if err != nil {
		return WriteResult{}, err
	}
	defer s.writeMu.Unlock()

	if err := ctx.Err(); err != nil {
		return WriteResult{Port: rawPort, LineEnding: lineEnding}, err
	}
	if sessionCtx.Err() != nil {
		return WriteResult{Port: rawPort, LineEnding: lineEnding}, portBusyError(rawPort, domain.PortStateClosed, "write")
	}

	written := 0
	for written < len(wire) {
		if err := ctx.Err(); err != nil {
			return WriteResult{Port: rawPort, BytesWritten: written, LineEnding: lineEnding}, err
		}
		if sessionCtx.Err() != nil {
			return WriteResult{Port: rawPort, BytesWritten: written, LineEnding: lineEnding}, portBusyError(rawPort, domain.PortStateClosed, "write")
		}
		n, writeErr := port.Write(wire[written:])
		if n < 0 || n > len(wire)-written {
			return WriteResult{Port: rawPort, BytesWritten: written, LineEnding: lineEnding}, domain.NewError(
				domain.ErrInternal,
				fmt.Sprintf("serial write on port %s returned invalid byte count %d", rawPort, n),
				"Check the serial port driver or transport implementation.",
			)
		}
		written += n
		if writeErr != nil {
			classified := ClassifyPortError(rawPort, writeErr)
			if written > 0 {
				if docErr, ok := domain.AsDoctorError(classified); ok {
					details := make(map[string]any, len(docErr.Details)+1)
					for k, v := range docErr.Details {
						details[k] = v
					}
					details["bytes_written"] = written
					docErr.Details = details
				}
			}
			return WriteResult{Port: rawPort, BytesWritten: written, LineEnding: lineEnding}, classified
		}
		if n == 0 {
			return WriteResult{Port: rawPort, BytesWritten: written, LineEnding: lineEnding}, domain.NewError(
				domain.ErrInternal,
				fmt.Sprintf("serial write on port %s made zero progress without error", rawPort),
				"Check the serial port driver or transport implementation.",
			)
		}
	}

	return WriteResult{
		Port:         rawPort,
		BytesWritten: written,
		LineEnding:   lineEnding,
	}, nil
}

// ResetMonitor pulses DTR/RTS modem control lines on an actively monitored port.
func (c *PortCoordinator) ResetMonitor(ctx context.Context, req ResetRequest) (ResetResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	key, err := fsguard.NormalizePortKey(req.Port)
	if err != nil {
		return ResetResult{}, err
	}
	mode, err := normalizeResetMode(req.Mode)
	if err != nil {
		return ResetResult{}, err
	}
	pulseMS, err := validateResetPulseMS(req.PulseMS)
	if err != nil {
		return ResetResult{}, err
	}

	if err := ctx.Err(); err != nil {
		return ResetResult{}, err
	}

	s, port, sessionCtx, rawPort, err := c.acquireActivePortForWrite(key, req.Port, "reset")
	if err != nil {
		return ResetResult{}, err
	}
	defer s.writeMu.Unlock()

	if err := ctx.Err(); err != nil {
		return ResetResult{}, err
	}
	if sessionCtx.Err() != nil {
		return ResetResult{}, portBusyError(rawPort, domain.PortStateClosed, "reset")
	}

	pulseCtx, cancelPulse := context.WithCancel(ctx)
	stopWatcher := context.AfterFunc(sessionCtx, cancelPulse)
	defer stopWatcher()
	defer cancelPulse()

	pulse := time.Duration(pulseMS) * time.Millisecond
	var sleepErr error
	var deassertErr error
	var deassertLine string

	switch mode {
	case ResetModeESP32:
		if err := port.SetDTR(false); err != nil {
			return ResetResult{}, ClassifyPortError(rawPort, err)
		}
		if err := port.SetRTS(true); err != nil {
			return ResetResult{}, ClassifyPortError(rawPort, err)
		}
		sleepErr = c.sleepCtx(pulseCtx, pulse)
		deassertLine = "RTS"
		deassertErr = port.SetRTS(false)
	case ResetModeDTR:
		if err := port.SetDTR(true); err != nil {
			return ResetResult{}, ClassifyPortError(rawPort, err)
		}
		sleepErr = c.sleepCtx(pulseCtx, pulse)
		deassertLine = "DTR"
		deassertErr = port.SetDTR(false)
	case ResetModeRTS:
		if err := port.SetRTS(true); err != nil {
			return ResetResult{}, ClassifyPortError(rawPort, err)
		}
		sleepErr = c.sleepCtx(pulseCtx, pulse)
		deassertLine = "RTS"
		deassertErr = port.SetRTS(false)
	}

	if deassertErr != nil {
		if sleepErr != nil {
			c.logger.Warn("failed to de-assert modem line after interrupted reset pulse",
				"port", rawPort,
				"mode", mode,
				"line", deassertLine,
				"error", deassertErr,
			)
		} else {
			return ResetResult{}, ClassifyPortError(rawPort, deassertErr)
		}
	}

	if sleepErr != nil {
		if err := ctx.Err(); err != nil {
			return ResetResult{}, err
		}
		if sessionCtx.Err() != nil {
			return ResetResult{}, domain.WrapError(
				domain.ErrPortBusyInState,
				fmt.Sprintf("serial monitor on port %s stopped during reset pulse", rawPort),
				"Start the monitor again before issuing another reset.",
				sleepErr,
			)
		}
		return ResetResult{}, sleepErr
	}

	return ResetResult{
		Port:    rawPort,
		Mode:    mode,
		PulseMS: pulseMS,
	}, nil
}

// acquireActivePortForWrite acquires s.writeMu and snapshots the active monitoring handle
// under lock ordering s.writeMu -> c.mu -> s.mu. On success, the caller owns s.writeMu.
func (c *PortCoordinator) acquireActivePortForWrite(key, reqPort, op string) (*portSession, SerialPort, context.Context, string, error) {
	for {
		c.mu.Lock()
		if c.closing {
			c.mu.Unlock()
			return nil, nil, nil, "", domain.NewError(
				domain.ErrPortBusyInState,
				"serial coordinator is shutting down",
				"Restart the server before issuing serial monitor commands.",
			)
		}
		s := c.sessions[key]
		c.mu.Unlock()
		if s == nil {
			return nil, nil, nil, "", portBusyError(reqPort, domain.PortStateClosed, op)
		}

		s.writeMu.Lock()
		s.mu.Lock()
		if s.retired {
			s.mu.Unlock()
			s.writeMu.Unlock()
			continue
		}
		if s.state != domain.PortStateMonitoring || s.port == nil || s.sessionCtx == nil {
			state := s.state
			s.mu.Unlock()
			s.writeMu.Unlock()
			return nil, nil, nil, "", portBusyError(reqPort, state, op)
		}
		port := s.port
		sessionCtx := s.sessionCtx
		rawPort := s.rawPort
		s.mu.Unlock()
		return s, port, sessionCtx, rawPort, nil
	}
}

// ReadMonitor flushes any idle partial line and reads buffered entries with cursor metadata.
// When WaitMS > 0 on an actively monitored port, it long-polls until data arrives,
// UntilPattern matches (if set), the session stops, WaitMS expires, or ctx is canceled.
// Safe to call even while an upload is active on the same port.
func (c *PortCoordinator) ReadMonitor(ctx context.Context, req ReadRequest) (ReadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	key, err := fsguard.NormalizePortKey(req.Port)
	if err != nil {
		return ReadResult{}, err
	}
	if req.WaitMS < 0 || req.WaitMS > MaxWaitMS {
		return ReadResult{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid wait_ms %d (must be between 0 and %d)", req.WaitMS, MaxWaitMS),
			fmt.Sprintf("Provide wait_ms in [0..%d].", MaxWaitMS),
		)
	}
	if len(req.UntilPattern) > MaxUntilPatternLen {
		return ReadResult{}, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("until_pattern exceeds maximum length (%d > %d)", len(req.UntilPattern), MaxUntilPatternLen),
			fmt.Sprintf("Provide a regex pattern of at most %d bytes.", MaxUntilPatternLen),
		)
	}
	var re *regexp.Regexp
	if req.UntilPattern != "" {
		re, err = regexp.Compile(req.UntilPattern)
		if err != nil {
			return ReadResult{}, domain.WrapError(
				domain.ErrValidation,
				fmt.Sprintf("invalid until_pattern regex: %v", err),
				"Provide a valid RE2 regular expression.",
				err,
			)
		}
	}

	c.mu.Lock()
	s := c.sessions[key]
	if s == nil {
		c.mu.Unlock()
		return ReadResult{}, nil
	}
	s.mu.Lock()
	buf := s.buf
	var readerDone chan struct{}
	if s.state == domain.PortStateMonitoring {
		readerDone = s.readerDone
	}
	s.mu.Unlock()
	c.mu.Unlock()

	if buf == nil {
		return ReadResult{}, nil
	}
	if req.WaitMS == 0 || readerDone == nil {
		buf.FlushIfIdle(c.clock.Now())
		res := buf.Read(req.Since, req.Limit)
		if re != nil {
			for _, e := range res.Entries {
				if re.MatchString(e.Text) {
					res.Matched = true
					break
				}
			}
		}
		return res, nil
	}

	wait := time.Duration(req.WaitMS) * time.Millisecond
	var deadlineCh <-chan time.Time
	if _, isReal := c.clock.(domain.RealClock); isReal {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		deadlineCh = timer.C
	} else {
		deadlineCh = c.clock.After(wait)
	}

	scanSince := req.Since
	var accum []LogEntry
	var cursorTruncated bool
	var oldestAvailable uint64
	var droppedEntries uint64
	nextCursor := req.Since
	firstBatch := true

	mergeBatch := func(batch ReadResult) bool {
		if firstBatch {
			oldestAvailable = batch.OldestAvailable
			cursorTruncated = batch.CursorTruncated
			nextCursor = batch.NextCursor
			firstBatch = false
		} else {
			if batch.CursorTruncated {
				cursorTruncated = true
				if oldestAvailable == 0 || batch.OldestAvailable > oldestAvailable {
					oldestAvailable = batch.OldestAvailable
				}
			} else if oldestAvailable == 0 && batch.OldestAvailable > 0 {
				oldestAvailable = batch.OldestAvailable
			}
		}
		droppedEntries = batch.DroppedEntries
		if batch.NextCursor > scanSince {
			scanSince = batch.NextCursor
			nextCursor = batch.NextCursor
		}
		matched := false
		if len(batch.Entries) > 0 {
			if re != nil {
				for _, e := range batch.Entries {
					if re.MatchString(e.Text) {
						matched = true
						break
					}
				}
			}
			accum = append(accum, batch.Entries...)
			if req.Limit > 0 && len(accum) > req.Limit {
				drop := len(accum) - req.Limit
				copy(accum, accum[drop:])
				accum = accum[:req.Limit]
			}
		}
		return matched
	}

	buildResult := func(matched bool) ReadResult {
		return ReadResult{
			Entries:         accum,
			NextCursor:      nextCursor,
			OldestAvailable: oldestAvailable,
			CursorTruncated: cursorTruncated,
			DroppedEntries:  droppedEntries,
			Matched:         matched,
		}
	}

	for {
		buf.FlushIfIdle(c.clock.Now())
		batch, watchCh := buf.ReadWithWatch(scanSince, req.Limit)
		if mergeBatch(batch) {
			return buildResult(true), nil
		}
		if re == nil && len(accum) > 0 {
			return buildResult(false), nil
		}
		if req.Limit > 0 && len(batch.Entries) == req.Limit {
			select {
			case <-ctx.Done():
				return ReadResult{}, ctx.Err()
			case <-deadlineCh:
				return buildResult(false), nil
			default:
			}
			continue
		}

		select {
		case <-watchCh:
			continue
		case <-readerDone:
			buf.FlushIfIdle(c.clock.Now())
			for {
				drainBatch := buf.Read(scanSince, req.Limit)
				if mergeBatch(drainBatch) {
					return buildResult(true), nil
				}
				if re == nil && len(accum) > 0 {
					return buildResult(false), nil
				}
				if req.Limit > 0 && len(drainBatch.Entries) == req.Limit {
					continue
				}
				break
			}
			return buildResult(false), nil
		case <-deadlineCh:
			return buildResult(false), nil
		case <-ctx.Done():
			return ReadResult{}, ctx.Err()
		}
	}
}

// ReadLatest flushes any idle partial line and returns the latest limit entries for portName.
func (c *PortCoordinator) ReadLatest(portName string, limit int) (ReadResult, error) {
	key, err := fsguard.NormalizePortKey(portName)
	if err != nil {
		return ReadResult{}, err
	}
	c.mu.Lock()
	s := c.sessions[key]
	if s == nil {
		c.mu.Unlock()
		return ReadResult{}, nil
	}
	s.mu.Lock()
	buf := s.buf
	s.mu.Unlock()
	c.mu.Unlock()

	if buf == nil {
		return ReadResult{}, nil
	}
	buf.FlushIfIdle(c.clock.Now())
	entries := buf.SnapshotLines(limit)
	stats := buf.Stats()
	res := ReadResult{
		Entries:         entries,
		NextCursor:      stats.LastSeq,
		OldestAvailable: stats.OldestSeq,
		DroppedEntries:  stats.DroppedEntries,
	}
	return res, nil
}

// StopMonitor deterministically stops a monitoring session and closes its OS handle.
// Stopping an already-closed port is idempotent; stopping a releasing/uploading port
// fast-fails with ErrPortBusyInState.
func (c *PortCoordinator) StopMonitor(ctx context.Context, portName string) (PortStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	key, err := fsguard.NormalizePortKey(portName)
	if err != nil {
		return PortStatus{}, err
	}

	c.mu.Lock()
	s := c.sessions[key]
	if s == nil {
		c.mu.Unlock()
		return PortStatus{
			Port:          portName,
			NormalizedKey: key,
			State:         domain.PortStateClosed,
		}, nil
	}
	s.mu.Lock()
	c.mu.Unlock()

	switch s.state {
	case domain.PortStateClosed:
		st := statusSnapshotLocked(s)
		buf := s.buf
		s.mu.Unlock()
		st.Buffer = flushAndStats(buf, c.clock.Now())
		return st, nil
	case domain.PortStateReleasing, domain.PortStateUploading:
		state := s.state
		s.mu.Unlock()
		return PortStatus{}, portBusyError(portName, state, "stop monitor")
	case domain.PortStateMonitoring:
		cancel, port, readerDone, buf := detachReaderLocked(s)
		s.state = domain.PortStateReleasing
		s.mu.Unlock()

		waitErr := c.stopReader(ctx, cancel, port, readerDone, buf)

		s.mu.Lock()
		if !s.retired {
			s.state = domain.PortStateClosed
			if waitErr != nil {
				s.lastErr = waitErr
			}
		}
		st := statusSnapshotLocked(s)
		rb := s.buf
		s.mu.Unlock()
		st.Buffer = flushAndStats(rb, c.clock.Now())
		return st, waitErr
	default:
		state := s.state
		s.mu.Unlock()
		return PortStatus{}, portBusyError(portName, state, "stop monitor")
	}
}

// WithUploadLock enforces exclusive port ownership across an upload callback fn.
// If the port was monitoring, it performs monitoring -> releasing -> uploading without
// any open/close probe, invokes fn with zero mutexes held, and optionally resumes
// monitoring after post-reset settling and bounded retry backoff.
func (c *PortCoordinator) WithUploadLock(ctx context.Context, req UploadLockRequest, fn func(context.Context) (UploadOutcome, error)) (UploadLockResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return UploadLockResult{}, domain.NewError(domain.ErrValidation, "upload callback must not be nil", "")
	}
	key, err := fsguard.NormalizePortKey(req.Port)
	if err != nil {
		return UploadLockResult{}, err
	}

	var s *portSession
	var wasMonitoring bool
	var savedBaud, savedDataBits int
	var savedRawPort string
	var cancel context.CancelFunc
	var port SerialPort
	var readerDone chan struct{}
	var buf *RingBuffer

	for {
		c.mu.Lock()
		if c.closing {
			c.mu.Unlock()
			return UploadLockResult{}, domain.NewError(
				domain.ErrPortBusyInState,
				"serial coordinator is shutting down",
				"Restart the server before uploading firmware.",
			)
		}
		s = c.sessions[key]
		if s == nil {
			c.evictClosedSessionsLocked(key)
			s = &portSession{
				key:     key,
				rawPort: req.Port,
				state:   domain.PortStateClosed,
			}
			c.sessions[key] = s
		}
		c.sessionUseSeq++
		useSeq := c.sessionUseSeq
		s.mu.Lock()
		c.mu.Unlock()

		if s.retired {
			s.mu.Unlock()
			continue
		}
		s.lastUsedSeq = useSeq
		switch s.state {
		case domain.PortStateReleasing, domain.PortStateUploading:
			state := s.state
			s.mu.Unlock()
			return UploadLockResult{}, portBusyError(req.Port, state, "upload")
		case domain.PortStateClosed:
			wasMonitoring = false
			s.rawPort = req.Port
			s.state = domain.PortStateUploading
			s.lastErr = nil
			s.mu.Unlock()
		case domain.PortStateMonitoring:
			wasMonitoring = true
			savedBaud = s.baudRate
			savedDataBits = s.dataBits
			savedRawPort = s.rawPort
			cancel, port, readerDone, buf = detachReaderLocked(s)
			s.state = domain.PortStateReleasing
			s.lastErr = nil
			s.mu.Unlock()
		default:
			state := s.state
			s.mu.Unlock()
			return UploadLockResult{}, portBusyError(req.Port, state, "upload")
		}
		break
	}

	completed := false
	readerStopped := !wasMonitoring
	defer func() {
		if completed {
			return
		}
		// Never swallow panics; ensure detached reader teardown and reset FSM to closed.
		if !readerStopped {
			_ = c.stopReader(context.Background(), cancel, port, readerDone, buf)
		}
		c.transitionClosed(s, domain.NewError(domain.ErrInternal, "upload aborted unexpectedly (panic)", ""))
	}()

	if wasMonitoring {
		stopErr := c.stopReader(ctx, cancel, port, readerDone, buf)
		readerStopped = true
		if stopErr != nil {
			c.transitionClosed(s, stopErr)
			completed = true
			return UploadLockResult{
				Port:          req.Port,
				WasMonitoring: true,
				FinalState:    domain.PortStateClosed,
			}, stopErr
		}
		if sleepErr := c.sleepCtx(ctx, c.releaseGrace); sleepErr != nil {
			c.transitionClosed(s, sleepErr)
			completed = true
			return UploadLockResult{
				Port:          req.Port,
				WasMonitoring: true,
				FinalState:    domain.PortStateClosed,
			}, sleepErr
		}

		c.mu.Lock()
		closing := c.closing
		s.mu.Lock()
		if closing || s.retired {
			if !s.retired {
				s.state = domain.PortStateClosed
			}
			s.mu.Unlock()
			c.mu.Unlock()
			completed = true
			return UploadLockResult{
				Port:          req.Port,
				WasMonitoring: true,
				FinalState:    domain.PortStateClosed,
			}, domain.NewError(domain.ErrPortBusyInState, "serial coordinator is shutting down", "")
		}
		s.state = domain.PortStateUploading
		s.mu.Unlock()
		c.mu.Unlock()
	}

	// Execute upload callback with ZERO mutexes held.
	outcome, uploadErr := fn(ctx)
	if uploadErr != nil {
		c.transitionClosed(s, uploadErr)
		completed = true
		return UploadLockResult{
			Port:          req.Port,
			WasMonitoring: wasMonitoring,
			FinalState:    domain.PortStateClosed,
			Outcome:       outcome,
		}, uploadErr
	}

	if !wasMonitoring || !req.ResumeMonitor {
		c.transitionClosed(s, nil)
		completed = true
		return UploadLockResult{
			Port:          req.Port,
			WasMonitoring: wasMonitoring,
			FinalState:    domain.PortStateClosed,
			Outcome:       outcome,
		}, nil
	}

	res := c.resumeAfterUpload(ctx, s, key, req.Port, savedRawPort, savedBaud, savedDataBits, outcome)
	completed = true
	return res, nil
}

func (c *PortCoordinator) resumeAfterUpload(
	ctx context.Context,
	s *portSession,
	origKey, origReqPort, savedRawPort string,
	baud, dataBits int,
	outcome UploadOutcome,
) UploadLockResult {
	res := UploadLockResult{
		Port:          origReqPort,
		WasMonitoring: true,
		FinalState:    domain.PortStateClosed,
		Outcome:       outcome,
	}

	targetRaw := savedRawPort
	if strings.TrimSpace(outcome.UpdatedUploadPort) != "" {
		targetRaw = outcome.UpdatedUploadPort
	}
	targetKey, err := fsguard.NormalizePortKey(targetRaw)
	if err != nil {
		c.transitionClosed(s, err)
		res.ResumeWarning = fmt.Sprintf("upload succeeded, but could not resume monitoring on invalid updated port %q: %v", targetRaw, err)
		return res
	}

	if sleepErr := c.sleepCtx(ctx, c.postResetSettle); sleepErr != nil {
		c.transitionClosed(s, sleepErr)
		res.ResumeWarning = fmt.Sprintf("upload succeeded, but post-reset wait before resuming %s was canceled: %v", targetRaw, sleepErr)
		return res
	}

	// Handle USB-CDC re-enumeration to a different normalized port key.
	if targetKey != origKey {
		c.mu.Lock()
		if c.closing {
			c.mu.Unlock()
			c.transitionClosed(s, nil)
			res.ResumeWarning = fmt.Sprintf("upload succeeded, but coordinator is shutting down; monitor on %s was not resumed", targetRaw)
			return res
		}
		if existing := c.sessions[targetKey]; existing != nil && existing != s {
			existing.mu.Lock()
			if existing.state != domain.PortStateClosed {
				existingState := existing.state
				existing.mu.Unlock()
				c.mu.Unlock()
				c.transitionClosed(s, nil)
				res.ResumeWarning = fmt.Sprintf("upload succeeded, but updated port %s is already busy in state %s; monitor was not resumed", targetRaw, existingState)
				return res
			}
			existing.retired = true
			existing.mu.Unlock()
		}
		s.mu.Lock()
		if s.retired {
			s.mu.Unlock()
			c.mu.Unlock()
			res.ResumeWarning = fmt.Sprintf("upload succeeded, but session for %s was retired before resuming %s", origReqPort, targetRaw)
			return res
		}
		delete(c.sessions, origKey)
		c.sessions[targetKey] = s
		s.key = targetKey
		s.rawPort = targetRaw
		s.mu.Unlock()
		c.mu.Unlock()
	}

	openCfg, err := (OpenConfig{
		Port:        targetRaw,
		BaudRate:    baud,
		DataBits:    dataBits,
		ReadTimeout: DefaultReadTimeout,
	}).Validate()
	if err != nil {
		c.transitionClosed(s, err)
		res.ResumeWarning = fmt.Sprintf("upload succeeded, but could not validate resume config for %s: %v", targetRaw, err)
		return res
	}

	var lastOpenErr error
	totalAttempts := len(c.resumeBackoff) + 1
	for attempt := 0; attempt < totalAttempts; attempt++ {
		if attempt > 0 {
			if sleepErr := c.sleepCtx(ctx, c.resumeBackoff[attempt-1]); sleepErr != nil {
				c.transitionClosed(s, sleepErr)
				res.ResumeWarning = fmt.Sprintf("upload succeeded, but retry wait to resume monitor on %s was canceled: %v", targetRaw, sleepErr)
				return res
			}
		}

		c.mu.Lock()
		closing := c.closing
		c.mu.Unlock()
		if closing {
			c.transitionClosed(s, nil)
			res.ResumeWarning = fmt.Sprintf("upload succeeded, but coordinator is shutting down; monitor on %s was not resumed", targetRaw)
			return res
		}

		port, openErr := c.opener.Open(ctx, openCfg)
		if openErr != nil {
			lastOpenErr = ClassifyPortError(openCfg.Port, openErr)
			c.logger.Warn("failed to reopen serial monitor after upload",
				"port", openCfg.Port,
				"attempt", attempt+1,
				"max_attempts", totalAttempts,
				"error", lastOpenErr,
			)
			continue
		}

		sessionCtx, cancel := context.WithCancel(context.Background())
		readerDone := make(chan struct{})

		c.mu.Lock()
		closing = c.closing
		s.mu.Lock()
		if closing || s.retired {
			if !s.retired {
				s.state = domain.PortStateClosed
			}
			s.mu.Unlock()
			c.mu.Unlock()
			cancel()
			_ = port.Close()
			close(readerDone)
			res.ResumeWarning = fmt.Sprintf("upload succeeded, but coordinator closed before monitor on %s resumed", targetRaw)
			return res
		}
		if s.buf == nil {
			s.buf = NewRingBuffer(c.bufCfg)
		}
		buf := s.buf
		s.rawPort = openCfg.Port
		s.state = domain.PortStateMonitoring
		s.port = port
		s.sessionCtx = sessionCtx
		s.cancel = cancel
		s.readerDone = readerDone
		s.monitorStartedAt = c.clock.Now()
		s.lastErr = nil
		s.mu.Unlock()
		c.mu.Unlock()

		go c.readLoop(s, sessionCtx, port, buf, openCfg.Port, readerDone)
		res.Resumed = true
		res.ResumedPort = openCfg.Port
		res.FinalState = domain.PortStateMonitoring
		return res
	}

	c.transitionClosed(s, lastOpenErr)
	res.ResumeWarning = fmt.Sprintf("upload succeeded, but failed to reopen serial monitor on %s after %d attempts: %v", targetRaw, totalAttempts, lastOpenErr)
	return res
}

// Status returns a point-in-time snapshot of a port's ownership state and buffer stats.
func (c *PortCoordinator) Status(portName string) PortStatus {
	key, err := fsguard.NormalizePortKey(portName)
	if err != nil {
		return PortStatus{
			Port:      portName,
			State:     domain.PortStateClosed,
			LastError: err.Error(),
		}
	}
	c.mu.Lock()
	s := c.sessions[key]
	if s == nil {
		c.mu.Unlock()
		return PortStatus{
			Port:          portName,
			NormalizedKey: key,
			State:         domain.PortStateClosed,
		}
	}
	s.mu.Lock()
	st := statusSnapshotLocked(s)
	buf := s.buf
	s.mu.Unlock()
	c.mu.Unlock()
	st.Buffer = flushAndStats(buf, c.clock.Now())
	return st
}

// ListStates returns snapshots of all tracked ports sorted by normalized key.
func (c *PortCoordinator) ListStates() []PortStatus {
	type pending struct {
		status PortStatus
		buf    *RingBuffer
	}
	now := c.clock.Now()
	c.mu.Lock()
	items := make([]pending, 0, len(c.sessions))
	for _, s := range c.sessions {
		s.mu.Lock()
		items = append(items, pending{
			status: statusSnapshotLocked(s),
			buf:    s.buf,
		})
		s.mu.Unlock()
	}
	c.mu.Unlock()

	out := make([]PortStatus, len(items))
	for i, it := range items {
		it.status.Buffer = flushAndStats(it.buf, now)
		out[i] = it.status
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].NormalizedKey < out[j].NormalizedKey
	})
	return out
}

// Diagnose runs boot-loop, wrong-baud, silence, and crash-marker heuristics on a port snapshot.
func (c *PortCoordinator) Diagnose(portName string) DiagnoseReport {
	now := c.clock.Now()
	key, err := fsguard.NormalizePortKey(portName)
	if err != nil {
		return Analyze(portName, c.heuristicsCfg, AnalysisInput{
			Now:       now,
			PortState: domain.PortStateClosed,
		})
	}

	c.mu.Lock()
	s := c.sessions[key]
	if s == nil {
		c.mu.Unlock()
		return Analyze(portName, c.heuristicsCfg, AnalysisInput{
			Now:       now,
			PortState: domain.PortStateClosed,
		})
	}
	s.mu.Lock()
	state := s.state
	baud := s.baudRate
	startedAt := s.monitorStartedAt
	buf := s.buf
	rawPort := s.rawPort
	s.mu.Unlock()
	c.mu.Unlock()

	input := AnalysisInput{
		Now:              now,
		PortState:        state,
		ConfiguredBaud:   baud,
		MonitorStartedAt: startedAt,
	}
	if buf != nil {
		snap := buf.DiagnosticSnapshot(now)
		input.LastByteAt = snap.Stats.LastByteAt
		input.TotalBytes = snap.Stats.TotalBytes
		input.Entries = snap.Entries
		input.RawTail = snap.RawTail
		input.RawTailWrapped = snap.RawTailWrapped
	}
	return Analyze(rawPort, c.heuristicsCfg, input)
}

// CloseAll prevents new operations and concurrently stops and closes all active sessions.
func (c *PortCoordinator) CloseAll(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	c.closing = true
	sessions := make([]*portSession, 0, len(c.sessions))
	for _, s := range c.sessions {
		sessions = append(sessions, s)
	}
	c.mu.Unlock()

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)

	for _, s := range sessions {
		s.mu.Lock()
		if s.state == domain.PortStateClosed && s.port == nil && s.readerDone == nil {
			s.mu.Unlock()
			continue
		}
		cancel, port, readerDone, buf := detachReaderLocked(s)
		if cancel == nil && port == nil && readerDone == nil {
			if s.state != domain.PortStateUploading {
				s.state = domain.PortStateClosed
			}
			s.mu.Unlock()
			continue
		}
		rawPort := s.rawPort
		s.state = domain.PortStateReleasing
		s.mu.Unlock()

		wg.Add(1)
		go func(sess *portSession, pName string, cn context.CancelFunc, pt SerialPort, rd chan struct{}, rb *RingBuffer) {
			defer wg.Done()
			err := c.stopReader(ctx, cn, pt, rd, rb)
			sess.mu.Lock()
			if !sess.retired {
				sess.state = domain.PortStateClosed
				if err != nil {
					sess.lastErr = err
				}
			}
			sess.mu.Unlock()
			if err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("close %s: %w", pName, err))
				mu.Unlock()
			}
		}(s, rawPort, cancel, port, readerDone, buf)
	}

	wg.Wait()
	return errors.Join(errs...)
}

func (c *PortCoordinator) readLoop(s *portSession, ctx context.Context, port SerialPort, buf *RingBuffer, rawPort string, readerDone chan struct{}) {
	defer close(readerDone)
	tmp := make([]byte, 4096)

	for {
		if ctx.Err() != nil {
			buf.FlushPartial(c.clock.Now())
			buf.Notify()
			return
		}
		n, err := port.Read(tmp)
		if n > 0 {
			buf.Append(tmp[:n], c.clock.Now())
		}
		if err != nil {
			if ctx.Err() != nil {
				buf.FlushPartial(c.clock.Now())
				buf.Notify()
				return
			}
			if isTimeoutErr(err) {
				buf.FlushIfIdle(c.clock.Now())
				continue
			}
			buf.FlushPartial(c.clock.Now())
			buf.Notify()
			var classified error
			if !errors.Is(err, io.EOF) {
				classified = ClassifyPortError(rawPort, err)
			}
			s.mu.Lock()
			if !s.retired && s.port == port && s.state == domain.PortStateMonitoring {
				s.state = domain.PortStateClosed
				s.port = nil
				s.sessionCtx = nil
				s.cancel = nil
				s.readerDone = nil
				s.lastErr = classified
			}
			s.mu.Unlock()
			_ = port.Close()
			return
		}
		if n == 0 {
			buf.FlushIfIdle(c.clock.Now())
		}
	}
}

func (c *PortCoordinator) stopReader(ctx context.Context, cancel context.CancelFunc, port SerialPort, readerDone chan struct{}, buf *RingBuffer) error {
	if cancel != nil {
		cancel()
	}
	if port != nil {
		if err := port.Close(); err != nil {
			c.logger.Warn("serial port close returned error", "error", err)
		}
	}
	var waitErr error
	if readerDone != nil {
		waitErr = c.waitReaderDone(ctx, readerDone)
	}
	if buf != nil {
		buf.FlushPartial(c.clock.Now())
	}
	return waitErr
}

func (c *PortCoordinator) waitReaderDone(ctx context.Context, readerDone chan struct{}) error {
	timer := time.NewTimer(c.readerWaitTimeout)
	defer timer.Stop()

	select {
	case <-readerDone:
		return nil
	case <-ctx.Done():
		return domain.WrapError(
			domain.ErrTimeout,
			"canceled while waiting for serial reader goroutine to exit",
			"Ensure the serial port handle is responsive and retry.",
			ctx.Err(),
		)
	case <-timer.C:
		return domain.NewError(
			domain.ErrTimeout,
			fmt.Sprintf("timed out after %s waiting for serial reader goroutine to exit", c.readerWaitTimeout),
			"Verify the USB-serial driver has not stalled; unplug and replug the board if the port remains unresponsive.",
		)
	}
}

func (c *PortCoordinator) sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	if _, isReal := c.clock.(domain.RealClock); isReal {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case <-c.clock.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *PortCoordinator) transitionClosed(s *portSession, lastErr error) {
	s.mu.Lock()
	if !s.retired {
		s.state = domain.PortStateClosed
		s.lastErr = lastErr
	}
	s.mu.Unlock()
}

func detachReaderLocked(s *portSession) (context.CancelFunc, SerialPort, chan struct{}, *RingBuffer) {
	cancel := s.cancel
	port := s.port
	readerDone := s.readerDone
	buf := s.buf
	s.sessionCtx = nil
	s.cancel = nil
	s.port = nil
	s.readerDone = nil
	return cancel, port, readerDone, buf
}

func (c *PortCoordinator) evictClosedSessionsLocked(keepKey string) {
	if len(c.sessions) < maxClosedSessions {
		return
	}
	type idleCandidate struct {
		key string
		seq uint64
		s   *portSession
	}
	var closed []idleCandidate
	for k, sess := range c.sessions {
		if k == keepKey {
			continue
		}
		sess.mu.Lock()
		isIdleClosed := sess.state == domain.PortStateClosed && sess.port == nil && sess.readerDone == nil
		seq := sess.lastUsedSeq
		sess.mu.Unlock()
		if isIdleClosed {
			closed = append(closed, idleCandidate{key: k, seq: seq, s: sess})
		}
	}
	if len(closed) < maxClosedSessions {
		return
	}
	sort.Slice(closed, func(i, j int) bool {
		return closed[i].seq < closed[j].seq
	})
	toEvict := len(closed) - maxClosedSessions + 1
	for i := 0; i < toEvict; i++ {
		cand := closed[i]
		cand.s.mu.Lock()
		stillClosed := cand.s.state == domain.PortStateClosed && cand.s.port == nil && cand.s.readerDone == nil
		if stillClosed {
			cand.s.retired = true
			delete(c.sessions, cand.key)
		}
		cand.s.mu.Unlock()
	}
}

func statusSnapshotLocked(s *portSession) PortStatus {
	st := PortStatus{
		Port:             s.rawPort,
		NormalizedKey:    s.key,
		State:            s.state,
		BaudRate:         s.baudRate,
		MonitorStartedAt: s.monitorStartedAt,
	}
	if s.lastErr != nil {
		st.LastError = s.lastErr.Error()
	}
	return st
}

func flushAndStats(buf *RingBuffer, now time.Time) BufferStats {
	if buf == nil {
		return BufferStats{}
	}
	buf.FlushIfIdle(now)
	return buf.Stats()
}

func portBusyError(port string, state domain.PortState, op string) *domain.DoctorError {
	return domain.NewError(
		domain.ErrPortBusyInState,
		fmt.Sprintf("cannot %s on port %s while in state %s", op, port, state),
		"Wait for the current operation to finish or stop the active monitor before retrying.",
	).WithDetails(map[string]any{
		"port":  port,
		"state": string(state),
		"op":    op,
	})
}

func normalizeLineEnding(raw string) (name string, suffix string, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", LineEndingLF:
		return LineEndingLF, "\n", nil
	case LineEndingCRLF:
		return LineEndingCRLF, "\r\n", nil
	case LineEndingCR:
		return LineEndingCR, "\r", nil
	case LineEndingNone:
		return LineEndingNone, "", nil
	default:
		return "", "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid line_ending %q", raw),
			"Supported line endings: lf (default), crlf, cr, none.",
		)
	}
}

func normalizeResetMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ResetModeESP32:
		return ResetModeESP32, nil
	case ResetModeDTR:
		return ResetModeDTR, nil
	case ResetModeRTS:
		return ResetModeRTS, nil
	default:
		return "", domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid reset mode %q", raw),
			"Supported reset modes: esp32 (default), dtr, rts.",
		)
	}
}

func validateResetPulseMS(pulseMS int) (int, error) {
	if pulseMS == 0 {
		return DefaultResetPulseMS, nil
	}
	if pulseMS < MinResetPulseMS || pulseMS > MaxResetPulseMS {
		return 0, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("invalid pulse_ms %d (must be between %d and %d)", pulseMS, MinResetPulseMS, MaxResetPulseMS),
			fmt.Sprintf("Provide pulse_ms in [%d..%d], or omit (0) for the default (%d ms).", MinResetPulseMS, MaxResetPulseMS, DefaultResetPulseMS),
		)
	}
	return pulseMS, nil
}

func isTimeoutErr(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}
