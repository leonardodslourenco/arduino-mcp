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

func stripCanonicalRootPrefix(canonicalRoot, rootPrefix string, elems []string) ([]string, bool) {
	if rootPrefix != "/" || !strings.HasPrefix(canonicalRoot, "/") {
		return nil, false
	}
	rootElems := strings.Split(canonicalRoot[1:], "/")
	i := 0
	for _, rseg := range rootElems {
		if rseg == "" {
			continue
		}
		for i < len(elems) && (elems[i] == "" || elems[i] == ".") {
			i++
		}
		if i >= len(elems) || elems[i] != rseg {
			return nil, false
		}
		i++
	}
	return elems[i:], true
}

func isNotDirErr(err error) bool {
	return errors.Is(err, syscall.ENOTDIR)
}

func dedupeKey(canonicalPath string) string {
	return canonicalPath
}

func isAbsInput(rawPath string) bool {
	return strings.HasPrefix(rawPath, "/")
}
