package arduino

import (
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/leonardodslourenco/arduino-mcp/internal/execx"
)

// CLIDiscoverySource identifies where the arduino-cli binary path was resolved from.
type CLIDiscoverySource string

const (
	CLISourceEnv        CLIDiscoverySource = "env"
	CLISourcePath       CLIDiscoverySource = "path"
	CLISourceArduinoIDE CLIDiscoverySource = "arduino_ide"
	CLISourceUserBin    CLIDiscoverySource = "user_bin"
	CLISourceDefault    CLIDiscoverySource = "default"
)

// CLIDiscoveryResult holds the resolved arduino-cli path and its discovery source.
type CLIDiscoveryResult struct {
	Path   string
	Source CLIDiscoverySource
}

// DiscoverCLI locates arduino-cli safely following precedence:
// env override -> PATH -> bundled Arduino IDE 2 -> standard user bin dirs -> default name.
// Non-regular files, Unix non-executables, and execx-disallowed shells/shims are skipped.
func DiscoverCLI(envPath string) CLIDiscoveryResult {
	return discoverCLI(envPath, runtime.GOOS, os.Getenv, exec.LookPath, os.Stat)
}

func discoverCLI(
	envPath string,
	goos string,
	getenv func(string) string,
	lookPath func(string) (string, error),
	statFn func(string) (os.FileInfo, error),
) CLIDiscoveryResult {
	if trimmed := strings.TrimSpace(envPath); trimmed != "" {
		return CLIDiscoveryResult{Path: trimmed, Source: CLISourceEnv}
	}

	if lookPath != nil {
		if found, err := lookPath(defaultBinaryPath); err == nil && isSafeExecutable(found, goos, statFn) {
			return CLIDiscoveryResult{Path: found, Source: CLISourcePath}
		}
	}

	for _, cand := range arduinoIDECandidates(goos, getenv) {
		if isSafeExecutable(cand, goos, statFn) {
			return CLIDiscoveryResult{Path: cand, Source: CLISourceArduinoIDE}
		}
	}

	for _, cand := range userBinCandidates(goos, getenv) {
		if isSafeExecutable(cand, goos, statFn) {
			return CLIDiscoveryResult{Path: cand, Source: CLISourceUserBin}
		}
	}

	return CLIDiscoveryResult{Path: defaultBinaryPath, Source: CLISourceDefault}
}

func isSafeExecutable(candidate, goos string, statFn func(string) (os.FileInfo, error)) bool {
	if strings.TrimSpace(candidate) == "" || statFn == nil {
		return false
	}
	if err := execx.ValidateBinarySafety(candidate); err != nil {
		return false
	}
	fi, err := statFn(candidate)
	if err != nil {
		return false
	}
	mode := fi.Mode()
	if !mode.IsRegular() {
		return false
	}
	if goos != "windows" && mode&0o111 == 0 {
		return false
	}
	return true
}

func arduinoIDECandidates(goos string, getenv func(string) string) []string {
	if getenv == nil {
		return nil
	}
	var out []string
	switch goos {
	case "windows":
		if base := strings.TrimSpace(getenv("LOCALAPPDATA")); base != "" {
			out = append(out, joinTargetOSPath(goos, base, "Programs", "Arduino IDE", "resources", "app", "lib", "backend", "resources", "arduino-cli.exe"))
		}
		if base := strings.TrimSpace(getenv("ProgramFiles")); base != "" {
			out = append(out, joinTargetOSPath(goos, base, "Arduino IDE", "resources", "app", "lib", "backend", "resources", "arduino-cli.exe"))
		}
		if base := strings.TrimSpace(getenv("ProgramFiles(x86)")); base != "" {
			out = append(out, joinTargetOSPath(goos, base, "Arduino IDE", "resources", "app", "lib", "backend", "resources", "arduino-cli.exe"))
		}
	case "darwin":
		out = append(out, "/Applications/Arduino IDE.app/Contents/Resources/app/lib/backend/resources/arduino-cli")
		if home := strings.TrimSpace(getenv("HOME")); home != "" {
			out = append(out, joinTargetOSPath(goos, home, "Applications", "Arduino IDE.app", "Contents", "Resources", "app", "lib", "backend", "resources", "arduino-cli"))
		}
	case "linux":
		out = append(out,
			"/opt/arduino-ide/resources/app/lib/backend/resources/arduino-cli",
			"/usr/lib/arduino-ide/resources/app/lib/backend/resources/arduino-cli",
		)
		if home := strings.TrimSpace(getenv("HOME")); home != "" {
			out = append(out, joinTargetOSPath(goos, home, "Applications", "arduino-ide", "resources", "app", "lib", "backend", "resources", "arduino-cli"))
		}
	}
	return out
}

func userBinCandidates(goos string, getenv func(string) string) []string {
	if getenv == nil {
		return nil
	}
	var out []string
	switch goos {
	case "windows":
		if base := strings.TrimSpace(getenv("USERPROFILE")); base != "" {
			out = append(out, joinTargetOSPath(goos, base, "go", "bin", "arduino-cli.exe"))
		}
		if base := strings.TrimSpace(getenv("LOCALAPPDATA")); base != "" {
			out = append(out, joinTargetOSPath(goos, base, "Arduino15", "arduino-cli.exe"))
		}
	case "darwin":
		out = append(out,
			"/opt/homebrew/bin/arduino-cli",
			"/usr/local/bin/arduino-cli",
		)
		if home := strings.TrimSpace(getenv("HOME")); home != "" {
			out = append(out,
				joinTargetOSPath(goos, home, "go", "bin", "arduino-cli"),
				joinTargetOSPath(goos, home, ".local", "bin", "arduino-cli"),
			)
		}
	case "linux":
		if home := strings.TrimSpace(getenv("HOME")); home != "" {
			out = append(out,
				joinTargetOSPath(goos, home, ".local", "bin", "arduino-cli"),
				joinTargetOSPath(goos, home, "go", "bin", "arduino-cli"),
			)
		}
		out = append(out, "/usr/local/bin/arduino-cli")
	}
	return out
}

func joinTargetOSPath(goos, base string, elems ...string) string {
	sep := "/"
	if goos == "windows" {
		sep = `\`
	}
	trimmedBase := strings.TrimRight(base, `\/`)
	if trimmedBase == "" {
		if goos != "windows" && strings.HasPrefix(base, "/") {
			return "/" + strings.Join(elems, sep)
		}
		return strings.Join(elems, sep)
	}
	parts := make([]string, 0, len(elems)+1)
	parts = append(parts, trimmedBase)
	for _, elem := range elems {
		e := strings.Trim(elem, `\/`)
		if e != "" {
			parts = append(parts, e)
		}
	}
	return strings.Join(parts, sep)
}
