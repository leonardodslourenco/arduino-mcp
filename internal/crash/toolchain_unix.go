//go:build !windows

package crash

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func exeSuffix() string {
	return ""
}

func isExecutableFile(info os.FileInfo) bool {
	return info != nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

func defaultArduinoDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(home) == "" {
		return "", errors.New("user home directory is empty")
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Arduino15"), nil
	}
	return filepath.Join(home, ".arduino15"), nil
}
