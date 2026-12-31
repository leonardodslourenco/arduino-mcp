package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun_Success(t *testing.T) {
	dir := t.TempDir()
	checksumsPath := filepath.Join(dir, "checksums.txt")
	outDir := filepath.Join(dir, "manifests")
	checksums := strings.Join([]string{
		"11111111111111111111111111111111111111111111111111111111111111aa  arduino-mcp_2.0.0_windows_amd64.zip",
		"22222222222222222222222222222222222222222222222222222222222222bb  arduino-mcp_2.0.0_windows_arm64.zip",
		"33333333333333333333333333333333333333333333333333333333333333cc  arduino-mcp_2.0.0_linux_amd64.tar.gz",
		"44444444444444444444444444444444444444444444444444444444444444dd  arduino-mcp_2.0.0_linux_arm64.tar.gz",
		"55555555555555555555555555555555555555555555555555555555555555ee  arduino-mcp_2.0.0_darwin_amd64.tar.gz",
		"66666666666666666666666666666666666666666666666666666666666666ff  arduino-mcp_2.0.0_darwin_arm64.tar.gz",
	}, "\n") + "\n"
	if err := os.WriteFile(checksumsPath, []byte(checksums), 0o600); err != nil {
		t.Fatalf("write checksums: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"--version", "v2.0.0",
		"--checksums", checksumsPath,
		"--out", outDir,
		"--repo", "octocat/arduino-mcp",
		"--winget-id", "OctoCat.ArduinoMCP",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run() exit code = %d, want 0; stderr=%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected stderr: %s", stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("stdout lines = %d (%v), want 5", len(lines), lines)
	}
	for _, p := range lines {
		if _, err := os.Stat(strings.TrimSpace(p)); err != nil {
			t.Errorf("reported file %q missing: %v", p, err)
		}
	}
}

func TestRun_ValidationFailure(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"--version", "bad-version",
		"--checksums", "nonexistent.txt",
		"--out", t.TempDir(),
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("run() exit code = 0, want non-zero")
	}
	if stdout.Len() != 0 {
		t.Errorf("unexpected stdout on error: %s", stdout.String())
	}
	if strings.TrimSpace(stderr.String()) == "" {
		t.Errorf("expected error message on stderr")
	}
}
