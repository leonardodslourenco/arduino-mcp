package main

import (
	"log/slog"
	"os"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/leonardodslourenco/arduino-mcp/internal/arduino"
	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

func TestLoadConfig_DefaultsAndOverrides(t *testing.T) {
	ws := t.TempDir()
	extra := t.TempDir()

	stubDiscover := func(envPath string) arduino.CLIDiscoveryResult {
		if strings.TrimSpace(envPath) != "" {
			return arduino.CLIDiscoveryResult{Path: strings.TrimSpace(envPath), Source: arduino.CLISourceEnv}
		}
		return arduino.CLIDiscoveryResult{Path: "arduino-cli", Source: arduino.CLISourceDefault}
	}

	// Defaults when env is empty.
	cfg, err := loadConfigWithDiscover(
		func(string) string { return "" },
		func() (string, error) { return ws, nil },
		stubDiscover,
	)
	if err != nil {
		t.Fatalf("loadConfig(defaults) error = %v", err)
	}
	if cfg.Workspace != ws {
		t.Errorf("Workspace = %q, want %q", cfg.Workspace, ws)
	}
	if cfg.CLIBinary != "arduino-cli" || cfg.CLIDiscoverySource != arduino.CLISourceDefault {
		t.Errorf("CLIBinary/Source = %q/%q, want arduino-cli/default", cfg.CLIBinary, cfg.CLIDiscoverySource)
	}
	if cfg.SlogLevel != slog.LevelInfo {
		t.Errorf("SlogLevel = %v, want %v", cfg.SlogLevel, slog.LevelInfo)
	}
	if cfg.MemConfig.WarnPct != 80 || cfg.MemConfig.CriticalPct != 90 {
		t.Errorf("MemConfig = %+v, want 80/90", cfg.MemConfig)
	}
	if len(cfg.ExtraBuildRoots) != 0 {
		t.Errorf("expected no ExtraBuildRoots, got %v", cfg.ExtraBuildRoots)
	}

	// Custom valid overrides.
	env := map[string]string{
		"ARDUINO_MCP_WORKSPACE":         ws,
		"ARDUINO_MCP_EXTRA_BUILD_ROOTS": extra,
		"ARDUINO_MCP_CLI_PATH":          "/custom/arduino-cli",
		"ARDUINO_MCP_LOG_LEVEL":         "DEBUG",
		"ARDUINO_MCP_MEM_WARN_PCT":      "75.5",
		"ARDUINO_MCP_MEM_CRITICAL_PCT":  "92.5",
	}
	cfg2, err := loadConfigWithDiscover(
		func(k string) string { return env[k] },
		func() (string, error) { return t.TempDir(), nil },
		stubDiscover,
	)
	if err != nil {
		t.Fatalf("loadConfig(custom) error = %v", err)
	}
	if cfg2.CLIBinary != "/custom/arduino-cli" || cfg2.CLIDiscoverySource != arduino.CLISourceEnv || cfg2.SlogLevel != slog.LevelDebug {
		t.Errorf("unexpected cfg2: %+v", cfg2)
	}
	if len(cfg2.ExtraBuildRoots) != 1 {
		t.Errorf("len(ExtraBuildRoots) = %d, want 1", len(cfg2.ExtraBuildRoots))
	}
	if cfg2.MemConfig.WarnPct != 75.5 || cfg2.MemConfig.CriticalPct != 92.5 {
		t.Errorf("MemConfig = %+v, want 75.5/92.5", cfg2.MemConfig)
	}

	// Auto-discovered IDE path populates CLIBinary and CLIDiscoverySource.
	cfg3, err := loadConfigWithDiscover(
		func(string) string { return "" },
		func() (string, error) { return ws, nil },
		func(string) arduino.CLIDiscoveryResult {
			return arduino.CLIDiscoveryResult{Path: "/opt/arduino-ide/arduino-cli", Source: arduino.CLISourceArduinoIDE}
		},
	)
	if err != nil {
		t.Fatalf("loadConfig(discovered) error = %v", err)
	}
	if cfg3.CLIBinary != "/opt/arduino-ide/arduino-cli" || cfg3.CLIDiscoverySource != arduino.CLISourceArduinoIDE {
		t.Errorf("unexpected cfg3 CLI discovery: %q / %q", cfg3.CLIBinary, cfg3.CLIDiscoverySource)
	}
}

func TestLoadConfig_ValidationErrors(t *testing.T) {
	ws := t.TempDir()
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"invalid log level", map[string]string{"ARDUINO_MCP_LOG_LEVEL": "trace"}},
		{"non-numeric warn", map[string]string{"ARDUINO_MCP_MEM_WARN_PCT": "abc"}},
		{"non-numeric critical", map[string]string{"ARDUINO_MCP_MEM_CRITICAL_PCT": "xyz"}},
		{"warn zero", map[string]string{"ARDUINO_MCP_MEM_WARN_PCT": "0"}},
		{"warn negative", map[string]string{"ARDUINO_MCP_MEM_WARN_PCT": "-10"}},
		{"critical over 100", map[string]string{"ARDUINO_MCP_MEM_CRITICAL_PCT": "101"}},
		{"warn greater than critical", map[string]string{"ARDUINO_MCP_MEM_WARN_PCT": "95", "ARDUINO_MCP_MEM_CRITICAL_PCT": "90"}},
		{"nonexistent extra root", map[string]string{"ARDUINO_MCP_EXTRA_BUILD_ROOTS": ws + string(os.PathSeparator) + "does-not-exist-xyz"}},
		{"nan warn", map[string]string{"ARDUINO_MCP_MEM_WARN_PCT": "NaN"}},
		{"inf warn", map[string]string{"ARDUINO_MCP_MEM_WARN_PCT": "+Inf"}},
		{"neg inf critical", map[string]string{"ARDUINO_MCP_MEM_CRITICAL_PCT": "-Inf"}},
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

func TestResolveVersion(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		readInfo   func() (*debug.BuildInfo, bool)
		want       string
	}{
		{
			name:       "explicit ldflags version",
			configured: "0.1.1",
			readInfo: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{Main: debug.Module{Version: "v9.9.9"}}, true
			},
			want: "0.1.1",
		},
		{
			name:       "explicit ldflags version with v prefix",
			configured: "v0.1.1",
			readInfo:   nil,
			want:       "0.1.1",
		},
		{
			name:       "go install module version fallback",
			configured: "dev",
			readInfo: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{Main: debug.Module{Version: "v0.1.1"}}, true
			},
			want: "0.1.1",
		},
		{
			name:       "clean prerelease tag",
			configured: "dev",
			readInfo: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{Main: debug.Module{Version: "v0.2.0-rc.1"}}, true
			},
			want: "0.2.0-rc.1",
		},
		{
			name:       "go 1.24+ dirty pseudo-version",
			configured: "dev",
			readInfo: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{
					Main: debug.Module{Version: "v0.1.1-0.20261224010309-7b77cdc11171+dirty"},
					Settings: []debug.BuildSetting{
						{Key: "vcs.revision", Value: "7b77cdc11171deadbeef"},
						{Key: "vcs.modified", Value: "true"},
					},
				}, true
			},
			want: "dev+7b77cdc-dirty",
		},
		{
			name:       "go 1.24+ clean pseudo-version",
			configured: "dev",
			readInfo: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{
					Main: debug.Module{Version: "v0.1.1-0.20261224010309-7b77cdc11171"},
					Settings: []debug.BuildSetting{
						{Key: "vcs.revision", Value: "7b77cdc11171deadbeef"},
						{Key: "vcs.modified", Value: "false"},
					},
				}, true
			},
			want: "dev+7b77cdc",
		},
		{
			name:       "dirty tagged checkout",
			configured: "dev",
			readInfo: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{
					Main: debug.Module{Version: "v0.1.0+dirty"},
					Settings: []debug.BuildSetting{
						{Key: "vcs.revision", Value: "7b77cdc11171deadbeef"},
						{Key: "vcs.modified", Value: "true"},
					},
				}, true
			},
			want: "dev+7b77cdc-dirty",
		},
		{
			name:       "literal v configured falls back to dev",
			configured: "v",
			readInfo:   nil,
			want:       "dev",
		},
		{
			name:       "devel build with clean vcs revision",
			configured: "dev",
			readInfo: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{
					Main: debug.Module{Version: "(devel)"},
					Settings: []debug.BuildSetting{
						{Key: "vcs.revision", Value: "abcdef1234567"},
						{Key: "vcs.modified", Value: "false"},
					},
				}, true
			},
			want: "dev+abcdef1",
		},
		{
			name:       "devel build with dirty vcs revision",
			configured: "dev",
			readInfo: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{
					Main: debug.Module{Version: "(devel)"},
					Settings: []debug.BuildSetting{
						{Key: "vcs.revision", Value: "abcdef1234567"},
						{Key: "vcs.modified", Value: "true"},
					},
				}, true
			},
			want: "dev+abcdef1-dirty",
		},
		{
			name:       "devel build without vcs metadata",
			configured: "dev",
			readInfo: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true
			},
			want: "dev",
		},
		{
			name:       "nil readBuildInfo fallback",
			configured: "dev",
			readInfo:   nil,
			want:       "dev",
		},
		{
			name:       "empty configured and unavailable buildInfo",
			configured: "   ",
			readInfo: func() (*debug.BuildInfo, bool) {
				return nil, false
			},
			want: "dev",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveVersion(tc.configured, tc.readInfo); got != tc.want {
				t.Fatalf("resolveVersion(%q) = %q, want %q", tc.configured, got, tc.want)
			}
		})
	}

	if got := resolveVersion(appVersion, debug.ReadBuildInfo); strings.TrimSpace(got) == "" {
		t.Fatalf("resolveVersion(appVersion, debug.ReadBuildInfo) returned empty string")
	}
}
