package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

func TestDoctorError_JSONAndUnwrap(t *testing.T) {
	cause := errors.New("underlying io error")
	err := domain.WrapError(
		domain.ErrPortAccessDenied,
		"failed to open COM5",
		"Close other serial monitors using COM5 and retry.",
		cause,
	).WithDetails(map[string]any{
		"port":      "COM5",
		"exit_code": 1,
	})

	if !errors.Is(err, cause) {
		t.Fatalf("expected errors.Is(err, cause) to be true")
	}
	if !domain.IsCode(err, domain.ErrPortAccessDenied) {
		t.Fatalf("expected domain.IsCode to match ErrPortAccessDenied")
	}
	if domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("expected domain.IsCode not to match ErrValidation")
	}
	if !strings.Contains(err.Error(), string(domain.ErrPortAccessDenied)) {
		t.Fatalf("expected Error() to include code, got %q", err.Error())
	}

	raw, marshalErr := json.Marshal(err)
	if marshalErr != nil {
		t.Fatalf("json.Marshal failed: %v", marshalErr)
	}

	var decoded map[string]any
	if unmarshalErr := json.Unmarshal(raw, &decoded); unmarshalErr != nil {
		t.Fatalf("json.Unmarshal failed: %v", unmarshalErr)
	}
	if decoded["code"] != "PORT_ACCESS_DENIED" {
		t.Fatalf("unexpected code: %v", decoded["code"])
	}
	if decoded["message"] != "failed to open COM5" {
		t.Fatalf("unexpected message: %v", decoded["message"])
	}
	if decoded["hint"] != "Close other serial monitors using COM5 and retry." {
		t.Fatalf("unexpected hint: %v", decoded["hint"])
	}
	if _, hasCause := decoded["cause"]; hasCause {
		t.Fatalf("expected cause to be excluded from JSON, got %s", string(raw))
	}
	if _, hasCauseUpper := decoded["Cause"]; hasCauseUpper {
		t.Fatalf("expected Cause to be excluded from JSON, got %s", string(raw))
	}
}

func TestDoctorError_AllErrorCodesDefined(t *testing.T) {
	codes := map[domain.ErrorCode]string{
		domain.ErrValidation:        "VALIDATION_ERROR",
		domain.ErrWorkspaceEscape:   "WORKSPACE_ESCAPE",
		domain.ErrCLINotFound:       "CLI_NOT_FOUND",
		domain.ErrToolchainNotFound: "TOOLCHAIN_NOT_FOUND",
		domain.ErrTimeout:           "TIMEOUT",
		domain.ErrOutputTruncated:   "OUTPUT_TRUNCATED",
		domain.ErrParseJSON:         "PARSE_JSON_ERROR",
		domain.ErrCompileFailed:     "COMPILE_FAILED",
		domain.ErrUploadFailed:      "UPLOAD_FAILED",
		domain.ErrELFNotFound:       "ELF_NOT_FOUND",
		domain.ErrStaleELF:          "STALE_ELF",
		domain.ErrPortNotFound:      "PORT_NOT_FOUND",
		domain.ErrPortAccessDenied:  "PORT_ACCESS_DENIED",
		domain.ErrPortBusyInState:   "PORT_BUSY_IN_STATE",
		domain.ErrCrashNotDetected:  "CRASH_NOT_DETECTED",
		domain.ErrInternal:          "INTERNAL_ERROR",
	}
	for got, want := range codes {
		if string(got) != want {
			t.Errorf("code mismatch: got %q, want %q", got, want)
		}
	}
}
