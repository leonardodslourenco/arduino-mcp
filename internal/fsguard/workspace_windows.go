//go:build windows

package fsguard

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"github.com/leonardodslourenco/arduino-doctor-mcp/internal/domain"
)

var (
	kernel32DLL                  = syscall.NewLazyDLL("kernel32.dll")
	procGetFinalPathNameByHandle = kernel32DLL.NewProc("GetFinalPathNameByHandleW")
)

// evalCanonicalPath resolves symlinks and NTFS directory junctions/mount points
// on Windows, including when the target path itself is a leaf junction.
func evalCanonicalPath(p string) (string, error) {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	finalPath, err := getFinalPathByHandle(resolved)
	if err != nil {
		return "", err
	}
	return filepath.Clean(finalPath), nil
}

func getFinalPathByHandle(p string) (string, error) {
	ptr, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	const (
		fileShareAll            = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
		fileFlagBackupSemantics = 0x02000000
		fileNameNormalized      = 0x0
		volumeNameDOS           = 0x0
	)
	h, err := syscall.CreateFile(
		ptr,
		0,
		fileShareAll,
		nil,
		syscall.OPEN_EXISTING,
		fileFlagBackupSemantics,
		0,
	)
	if err != nil {
		return "", err
	}
	defer syscall.CloseHandle(h)

	buf := make([]uint16, 260)
	for {
		n, _, callErr := procGetFinalPathNameByHandle.Call(
			uintptr(h),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
			uintptr(fileNameNormalized|volumeNameDOS),
		)
		if n == 0 {
			return "", callErr
		}
		if int(n) < len(buf) {
			raw := syscall.UTF16ToString(buf[:n])
			return stripWin32ExtendedPrefix(raw), nil
		}
		buf = make([]uint16, n+1)
	}
}

func stripWin32ExtendedPrefix(p string) string {
	if strings.HasPrefix(p, `\\?\UNC\`) {
		return `\\` + strings.TrimPrefix(p, `\\?\UNC\`)
	}
	return strings.TrimPrefix(p, `\\?\`)
}

func isDisallowedVolume(p string) bool {
	vol := filepath.VolumeName(p)
	if vol == "" {
		return false
	}
	return !isASCIIWinDrive(vol)
}

func isASCIIWinDrive(vol string) bool {
	if len(vol) != 2 || vol[1] != ':' {
		return false
	}
	c := vol[0]
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isWithinRoot(canonicalRoot, canonicalTarget string) bool {
	rootClean := filepath.Clean(canonicalRoot)
	targetClean := filepath.Clean(canonicalTarget)

	rootVol := filepath.VolumeName(rootClean)
	targetVol := filepath.VolumeName(targetClean)
	if !strings.EqualFold(rootVol, targetVol) {
		return false
	}

	if strings.EqualFold(rootClean, targetClean) {
		return true
	}

	prefix := rootClean
	if !strings.HasSuffix(prefix, `\`) {
		prefix += `\`
	}
	if len(targetClean) < len(prefix) {
		return false
	}
	return strings.EqualFold(targetClean[:len(prefix)], prefix)
}

func isSamePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func splitRootAndElems(rawPath, canonicalRoot string) (bool, string, []string, error) {
	vol := filepath.VolumeName(rawPath)
	if vol != "" {
		rest := rawPath[len(vol):]
		if rest == "" || (rest[0] != '\\' && rest[0] != '/') {
			return false, "", nil, domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("drive-relative path %q is not permitted", rawPath),
				"Use either a relative path within the workspace or a full absolute path with a root separator.",
			)
		}
		if strings.ContainsRune(rest, ':') {
			return false, "", nil, domain.NewError(
				domain.ErrValidation,
				fmt.Sprintf("path %q contains an invalid ':' character", rawPath),
				"Alternate data streams and embedded colons are not permitted.",
			)
		}
		return true, vol + `\`, splitWindowsSegments(rest), nil
	}

	if strings.ContainsRune(rawPath, ':') {
		return false, "", nil, domain.NewError(
			domain.ErrValidation,
			fmt.Sprintf("path %q contains an invalid ':' character", rawPath),
			"Provide a clean relative or full absolute path.",
		)
	}

	if strings.HasPrefix(rawPath, `\`) || strings.HasPrefix(rawPath, `/`) {
		rootVol := filepath.VolumeName(canonicalRoot)
		return true, rootVol + `\`, splitWindowsSegments(rawPath), nil
	}

	return false, "", splitWindowsSegments(rawPath), nil
}

func splitWindowsSegments(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == '\\' || r == '/'
	})
}

func isNotDirErr(err error) bool {
	const errDirectory syscall.Errno = 267 // ERROR_DIRECTORY
	return errors.Is(err, syscall.ENOTDIR) || errors.Is(err, errDirectory)
}

func dedupeKey(canonicalPath string) string {
	return strings.ToLower(canonicalPath)
}
