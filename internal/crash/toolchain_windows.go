//go:build windows

package crash

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func exeSuffix() string {
	return ".exe"
}

func isExecutableFile(info os.FileInfo) bool {
	return info != nil && info.Mode().IsRegular()
}

func defaultArduinoDataDir() (string, error) {
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		return filepath.Join(localAppData, "Arduino15"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(home) == "" {
		return "", errors.New("user home directory is empty")
	}
	return filepath.Join(home, "AppData", "Local", "Arduino15"), nil
}
