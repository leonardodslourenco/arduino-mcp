package domain

import (
	"errors"
	"fmt"
)

// ErrorCode identifies a machine-readable failure category returned across
// subsystems and MCP tool boundaries.
type ErrorCode string

const (
	ErrValidation        ErrorCode = "VALIDATION_ERROR"
	ErrWorkspaceEscape   ErrorCode = "WORKSPACE_ESCAPE"
	ErrCLINotFound       ErrorCode = "CLI_NOT_FOUND"
	ErrToolchainNotFound ErrorCode = "TOOLCHAIN_NOT_FOUND"
	ErrTimeout           ErrorCode = "TIMEOUT"
	ErrOutputTruncated   ErrorCode = "OUTPUT_TRUNCATED"
	ErrParseJSON         ErrorCode = "PARSE_JSON_ERROR"
	ErrCompileFailed     ErrorCode = "COMPILE_FAILED"
	ErrCoreNotInstalled  ErrorCode = "CORE_NOT_INSTALLED"
	ErrLibraryMissing    ErrorCode = "LIBRARY_MISSING"
	ErrInstallFailed     ErrorCode = "INSTALL_FAILED"
	ErrUploadFailed      ErrorCode = "UPLOAD_FAILED"
	ErrELFNotFound       ErrorCode = "ELF_NOT_FOUND"
	ErrStaleELF          ErrorCode = "STALE_ELF"
	ErrPortNotFound      ErrorCode = "PORT_NOT_FOUND"
	ErrPortAccessDenied  ErrorCode = "PORT_ACCESS_DENIED"
	ErrPortBusyInState   ErrorCode = "PORT_BUSY_IN_STATE"
	ErrCrashNotDetected  ErrorCode = "CRASH_NOT_DETECTED"
	ErrInternal          ErrorCode = "INTERNAL_ERROR"
)

// DoctorError is the structured error type used across arduino-mcp.
type DoctorError struct {
	Code    ErrorCode      `json:"code"`
	Message string         `json:"message"`
	Hint    string         `json:"hint,omitempty"`
	Details map[string]any `json:"details,omitempty"`
	Cause   error          `json:"-"`
}

// NewError creates a structured DoctorError without an underlying cause.
func NewError(code ErrorCode, message, hint string) *DoctorError {
	return &DoctorError{
		Code:    code,
		Message: message,
		Hint:    hint,
	}
}

// WrapError creates a structured DoctorError wrapping an underlying cause.
func WrapError(code ErrorCode, message, hint string, cause error) *DoctorError {
	return &DoctorError{
		Code:    code,
		Message: message,
		Hint:    hint,
		Cause:   cause,
	}
}

// WithDetails attaches structured diagnostic fields to the error and returns it.
func (e *DoctorError) WithDetails(details map[string]any) *DoctorError {
	if e == nil || len(details) == 0 {
		return e
	}
	if e.Details == nil {
		e.Details = make(map[string]any, len(details))
	}
	for k, v := range details {
		e.Details[k] = v
	}
	return e
}

// Error implements the error interface.
func (e *DoctorError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap returns the underlying cause for errors.Is and errors.As compatibility.
func (e *DoctorError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// AsDoctorError extracts a *DoctorError from an error chain if present.
func AsDoctorError(err error) (*DoctorError, bool) {
	if err == nil {
		return nil, false
	}
	var docErr *DoctorError
	if errors.As(err, &docErr) {
		return docErr, true
	}
	return nil, false
}

// IsCode reports whether err wraps a *DoctorError with the given ErrorCode.
func IsCode(err error, code ErrorCode) bool {
	docErr, ok := AsDoctorError(err)
	return ok && docErr.Code == code
}
