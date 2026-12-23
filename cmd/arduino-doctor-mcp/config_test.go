package main

import (
	"os"
	"strings"
	"testing"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

func TestLoadConfig_DefaultsAndOverrides(t *testing.T) {
	ws := t.TempDir()
	extra := t.TempDir()

	// Defaults when env is empty.
	cfg, err := loadConfig(
		func(string) string { return "" },
		func() (string, error) { return ws, nil },
	)
	if err != nil {
		t.Fatalf("loadConfig(defaults) error = %v", err)
	}
	if cfg.Workspace != ws {
		t.Errorf("Workspace = %q, want %q", cfg.Workspace, ws)
	}
	if cfg.CLIBinary != "arduino-cli" {
		t.Errorf("CLIBinary = %q, want arduino-cli", cfg.CLIBinary)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("LogLevel = %q, want info", cfg.LogLevel)
	}
	if cfg.MemConfig.WarnPct != 80 || cfg.MemConfig.CriticalPct != 90 {
		t.Errorf("MemConfig = %+v, want 80/90", cfg.MemConfig)
	}
	if len(cfg.ExtraBuildRoots) != 0 {
		t.Errorf("expected no ExtraBuildRoots, got %v", cfg.ExtraBuildRoots)
	}

	// Custom valid overrides.
	env := map[string]string{
		"ARDUINO_DOCTOR_WORKSPACE":         ws,
		"ARDUINO_DOCTOR_EXTRA_BUILD_ROOTS": extra,
		"ARDUINO_DOCTOR_CLI_PATH":          "/custom/arduino-cli",
		"ARDUINO_DOCTOR_LOG_LEVEL":         "DEBUG",
		"ARDUINO_DOCTOR_MEM_WARN_PCT":      "75.5",
		"ARDUINO_DOCTOR_MEM_CRITICAL_PCT":  "92.5",
	}
	cfg2, err := loadConfig(
		func(k string) string { return env[k] },
		func() (string, error) { return t.TempDir(), nil },
	)
	if err != nil {
		t.Fatalf("loadConfig(custom) error = %v", err)
	}
	if cfg2.CLIBinary != "/custom/arduino-cli" || cfg2.LogLevel != "debug" {
		t.Errorf("unexpected cfg2: %+v", cfg2)
	}
	if len(cfg2.ExtraBuildRoots) != 1 {
		t.Errorf("len(ExtraBuildRoots) = %d, want 1", len(cfg2.ExtraBuildRoots))
	}
	if cfg2.MemConfig.WarnPct != 75.5 || cfg2.MemConfig.CriticalPct != 92.5 {
		t.Errorf("MemConfig = %+v, want 75.5/92.5", cfg2.MemConfig)
	}
}

func TestLoadConfig_ValidationErrors(t *testing.T) {
	ws := t.TempDir()
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"invalid log level", map[string]string{"ARDUINO_DOCTOR_LOG_LEVEL": "trace"}},
		{"non-numeric warn", map[string]string{"ARDUINO_DOCTOR_MEM_WARN_PCT": "abc"}},
		{"non-numeric critical", map[string]string{"ARDUINO_DOCTOR_MEM_CRITICAL_PCT": "xyz"}},
		{"warn zero", map[string]string{"ARDUINO_DOCTOR_MEM_WARN_PCT": "0"}},
		{"warn negative", map[string]string{"ARDUINO_DOCTOR_MEM_WARN_PCT": "-10"}},
		{"critical over 100", map[string]string{"ARDUINO_DOCTOR_MEM_CRITICAL_PCT": "101"}},
		{"warn greater than critical", map[string]string{"ARDUINO_DOCTOR_MEM_WARN_PCT": "95", "ARDUINO_DOCTOR_MEM_CRITICAL_PCT": "90"}},
		{"nonexistent extra root", map[string]string{"ARDUINO_DOCTOR_EXTRA_BUILD_ROOTS": ws + string(os.PathSeparator) + "does-not-exist-xyz"}},
		{"nan warn", map[string]string{"ARDUINO_DOCTOR_MEM_WARN_PCT": "NaN"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfig(
				func(k string) string { return tc.env[k] },
				func() (string, error) { return ws, nil },
			)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !domain.IsCode(err, domain.ErrValidation) {
				t.Fatalf("expected VALIDATION_ERROR for %s, got %v", tc.name, err)
			}
			if strings.TrimSpace(err.Error()) == "" {
				t.Fatalf("empty error message")
			}
		})
	}
}
