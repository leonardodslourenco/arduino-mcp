//go:build !windows

package fsguard

import (
	"errors"
	"path/filepath"
	"strings"
	"syscall"
)

func isDisallowedVolume(string) bool {
	return false
}

func evalCanonicalPath(p string) (string, error) {
	return filepath.EvalSymlinks(p)
}

func isWithinRoot(canonicalRoot, canonicalTarget string) bool {
	rootClean := filepath.Clean(canonicalRoot)
	targetClean := filepath.Clean(canonicalTarget)

	if rootClean == targetClean {
		return true
	}

	prefix := rootClean
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return strings.HasPrefix(targetClean, prefix)
}

func isSamePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

func splitRootAndElems(rawPath, _ string) (bool, string, []string, error) {
	if strings.HasPrefix(rawPath, "/") {
		return true, "/", strings.Split(rawPath[1:], "/"), nil
	}
	return false, "", strings.Split(rawPath, "/"), nil
}

func isNotDirErr(err error) bool {
	return errors.Is(err, syscall.ENOTDIR)
}

func dedupeKey(canonicalPath string) string {
	return canonicalPath
}
