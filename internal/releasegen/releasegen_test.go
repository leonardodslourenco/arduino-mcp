package releasegen

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseChecksums_Valid(t *testing.T) {
	hashA := "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
	hashB := "ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789"
	input := strings.Join([]string{
		"",
		hashA + "  arduino-mcp_2.0.0_windows_amd64.zip",
		hashB + " *arduino-mcp_2.0.0_linux_amd64.tar.gz",
		"",
	}, "\r\n") + "\r\n"

	got, err := ParseChecksums(strings.NewReader(input))
	if err != nil {
		t.Fatalf("ParseChecksums() unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ParseChecksums() len = %d, want 2", len(got))
	}
	if got["arduino-mcp_2.0.0_windows_amd64.zip"] != hashA {
		t.Errorf("windows_amd64 hash = %q, want %q", got["arduino-mcp_2.0.0_windows_amd64.zip"], hashA)
	}
	wantB := strings.ToLower(hashB)
	if got["arduino-mcp_2.0.0_linux_amd64.tar.gz"] != wantB {
		t.Errorf("linux_amd64 hash = %q, want lowercase %q", got["arduino-mcp_2.0.0_linux_amd64.tar.gz"], wantB)
	}
}

func TestParseChecksums_RejectsInvalidInputs(t *testing.T) {
	validHash := strings.Repeat("a", 64)

	cases := []struct {
		name  string
		input string
	}{
		{
			name:  "short hash",
			input: strings.Repeat("a", 63) + "  file.zip\n",
		},
		{
			name:  "non-hex hash",
			input: strings.Repeat("g", 64) + "  file.zip\n",
		},
		{
			name:  "single space separator",
			input: validHash + " file.zip\n",
		},
		{
			name:  "missing filename",
			input: validHash + "  \n",
		},
		{
			name:  "duplicate filename",
			input: validHash + "  file.zip\n" + validHash + " *file.zip\n",
		},
		{
			name:  "forward slash traversal",
			input: validHash + "  sub/file.zip\n",
		},
		{
			name:  "backslash traversal",
			input: validHash + "  sub\\file.zip\n",
		},
		{
			name:  "dotdot traversal",
			input: validHash + "  ..file.zip\n",
		},
		{
			name:  "control char in filename",
			input: validHash + "  file\x00.zip\n",
		},
		{
			name:  "control char tab in filename",
			input: validHash + "  file\t.zip\n",
		},
		{
			name:  "filename whitespace only",
			input: validHash + "     \n",
		},
		{
			name:  "exceeds 1 MiB limit",
			input: string(bytes.Repeat([]byte(" "), (1<<20)+1)),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseChecksums(strings.NewReader(tc.input))
			if err == nil {
				t.Fatalf("ParseChecksums(%s) = nil error, want error", tc.name)
			}
		})
	}
}

func syntheticChecksums(version string) (string, map[string]string) {
	hashes := map[string]string{
		"arduino-mcp_" + version + "_windows_amd64.zip":   "11111111111111111111111111111111111111111111111111111111111111aa",
		"arduino-mcp_" + version + "_windows_arm64.zip":   "22222222222222222222222222222222222222222222222222222222222222bb",
		"arduino-mcp_" + version + "_linux_amd64.tar.gz":  "33333333333333333333333333333333333333333333333333333333333333cc",
		"arduino-mcp_" + version + "_linux_arm64.tar.gz":  "44444444444444444444444444444444444444444444444444444444444444dd",
		"arduino-mcp_" + version + "_darwin_amd64.tar.gz": "55555555555555555555555555555555555555555555555555555555555555ee",
		"arduino-mcp_" + version + "_darwin_arm64.tar.gz": "66666666666666666666666666666666666666666666666666666666666666ff",
	}
	var b strings.Builder
	// Mix uppercase in input to verify lowercase (Scoop/Homebrew) and uppercase (Winget) normalization.
	for name, h := range hashes {
		if strings.Contains(name, "windows_amd64") {
			b.WriteString(strings.ToUpper(h))
		} else {
			b.WriteString(h)
		}
		b.WriteString("  ")
		b.WriteString(name)
		b.WriteByte('\n')
	}
	return b.String(), hashes
}

func TestGenerate_Validation(t *testing.T) {
	dir := t.TempDir()
	checksumText, _ := syntheticChecksums("2.0.0")
	checksumsPath := filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(checksumsPath, []byte(checksumText), 0o600); err != nil {
		t.Fatalf("write checksums: %v", err)
	}

	cases := []struct {
		name string
		cfg  Config
	}{
		{
			name: "empty version",
			cfg:  Config{Version: "", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid version",
			cfg:  Config{Version: "2.0", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid version shell chars",
			cfg:  Config{Version: "2.0.0;rm", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid tag missing v",
			cfg:  Config{Version: "2.0.0", Tag: "2.0.0", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "tag version mismatch",
			cfg:  Config{Version: "2.0.0", Tag: "v2.0.1", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid repo missing slash",
			cfg:  Config{Version: "2.0.0", Repo: "invalidrepo", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid repo extra slash",
			cfg:  Config{Version: "2.0.0", Repo: "a/b/c", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid repo traversal",
			cfg:  Config{Version: "2.0.0", Repo: "owner/../repo", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid winget id missing dot",
			cfg:  Config{Version: "2.0.0", WingetID: "ArduinoMCP", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid winget id dotdot",
			cfg:  Config{Version: "2.0.0", WingetID: "Foo..Bar", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid winget id path sep",
			cfg:  Config{Version: "2.0.0", WingetID: "Foo/Bar.Baz", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "invalid winget id whitespace",
			cfg:  Config{Version: "2.0.0", WingetID: "Foo.Bar Baz", ChecksumsPath: checksumsPath, OutDir: filepath.Join(dir, "out")},
		},
		{
			name: "empty outdir",
			cfg:  Config{Version: "2.0.0", ChecksumsPath: checksumsPath, OutDir: ""},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Generate(tc.cfg); err == nil {
				t.Fatalf("Generate(%s) = nil error, want error", tc.name)
			}
		})
	}
}

func TestGenerate_RejectsMissingArchive(t *testing.T) {
	allArchives := []string{
		"arduino-mcp_2.0.0_windows_amd64.zip",
		"arduino-mcp_2.0.0_windows_arm64.zip",
		"arduino-mcp_2.0.0_linux_amd64.tar.gz",
		"arduino-mcp_2.0.0_linux_arm64.tar.gz",
		"arduino-mcp_2.0.0_darwin_amd64.tar.gz",
		"arduino-mcp_2.0.0_darwin_arm64.tar.gz",
	}
	dir := t.TempDir()
	_, hashes := syntheticChecksums("2.0.0")

	for _, omit := range allArchives {
		t.Run("missing_"+omit, func(t *testing.T) {
			var b strings.Builder
			for _, name := range allArchives {
				if name == omit {
					continue
				}
				b.WriteString(hashes[name] + "  " + name + "\n")
			}
			cPath := filepath.Join(dir, "checksums_"+omit+".txt")
			if err := os.WriteFile(cPath, []byte(b.String()), 0o600); err != nil {
				t.Fatalf("write checksums: %v", err)
			}
			_, err := Generate(Config{
				Version:       "2.0.0",
				ChecksumsPath: cPath,
				OutDir:        filepath.Join(dir, "out_"+omit),
			})
			if err == nil {
				t.Fatalf("Generate() succeeded with missing archive %q", omit)
			}
			if !strings.Contains(err.Error(), omit) {
				t.Errorf("error = %q, want mention of missing archive %q", err.Error(), omit)
			}
		})
	}
}

func TestGenerate_ManifestsAndDeterminism(t *testing.T) {
	dir := t.TempDir()
	checksumText, hashes := syntheticChecksums("2.0.0")
	checksumsPath := filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(checksumsPath, []byte(checksumText), 0o600); err != nil {
		t.Fatalf("write checksums: %v", err)
	}

	out1 := filepath.Join(dir, "run1")
	out2 := filepath.Join(dir, "run2")

	// Pass Version with leading 'v' to confirm normalization & default Tag/Repo/WingetID.
	files1, err := Generate(Config{
		Version:       "v2.0.0",
		ChecksumsPath: checksumsPath,
		OutDir:        out1,
	})
	if err != nil {
		t.Fatalf("Generate(run1) error: %v", err)
	}
	files2, err := Generate(Config{
		Version:       "2.0.0",
		Tag:           "v2.0.0",
		Repo:          DefaultRepo,
		WingetID:      DefaultWingetID,
		ChecksumsPath: checksumsPath,
		OutDir:        out2,
	})
	if err != nil {
		t.Fatalf("Generate(run2) error: %v", err)
	}
	if len(files1) != 5 || len(files2) != 5 {
		t.Fatalf("generated file count = (%d, %d), want 5 each", len(files1), len(files2))
	}

	// Verify byte-for-byte determinism and LF-only endings.
	for i := range files1 {
		rel1, err := filepath.Rel(out1, files1[i])
		if err != nil {
			t.Fatalf("rel1: %v", err)
		}
		rel2, err := filepath.Rel(out2, files2[i])
		if err != nil {
			t.Fatalf("rel2: %v", err)
		}
		if rel1 != rel2 {
			t.Fatalf("file order/path mismatch: %q vs %q", rel1, rel2)
		}
		b1, err := os.ReadFile(files1[i])
		if err != nil {
			t.Fatalf("read %s: %v", files1[i], err)
		}
		b2, err := os.ReadFile(files2[i])
		if err != nil {
			t.Fatalf("read %s: %v", files2[i], err)
		}
		if !bytes.Equal(b1, b2) {
			t.Errorf("non-deterministic output for %s", rel1)
		}
		if bytes.Contains(b1, []byte("\r")) {
			t.Errorf("CR found in %s, want LF-only", rel1)
		}
	}

	// 1. Validate Scoop JSON round-trip.
	scoopBytes, err := os.ReadFile(filepath.Join(out1, "scoop", "arduino-mcp.json"))
	if err != nil {
		t.Fatalf("read scoop manifest: %v", err)
	}
	var scoop struct {
		Version      string `json:"version"`
		Description  string `json:"description"`
		Homepage     string `json:"homepage"`
		License      string `json:"license"`
		Bin          string `json:"bin"`
		Architecture map[string]struct {
			URL  string `json:"url"`
			Hash string `json:"hash"`
		} `json:"architecture"`
		Checkver struct {
			GitHub string `json:"github"`
		} `json:"checkver"`
		Autoupdate struct {
			Architecture map[string]struct {
				URL string `json:"url"`
			} `json:"architecture"`
			Hash struct {
				URL string `json:"url"`
			} `json:"hash"`
		} `json:"autoupdate"`
	}
	if err := json.Unmarshal(scoopBytes, &scoop); err != nil {
		t.Fatalf("unmarshal scoop json: %v", err)
	}
	if scoop.Version != "2.0.0" || scoop.License != "MIT" || scoop.Bin != "arduino-mcp.exe" {
		t.Errorf("unexpected scoop metadata: %+v", scoop)
	}
	if scoop.Homepage != "https://github.com/"+DefaultRepo {
		t.Errorf("scoop homepage = %q", scoop.Homepage)
	}
	if scoop.Architecture["64bit"].Hash != hashes["arduino-mcp_2.0.0_windows_amd64.zip"] {
		t.Errorf("scoop 64bit hash = %q, want lowercase %q", scoop.Architecture["64bit"].Hash, hashes["arduino-mcp_2.0.0_windows_amd64.zip"])
	}
	if scoop.Architecture["arm64"].Hash != hashes["arduino-mcp_2.0.0_windows_arm64.zip"] {
		t.Errorf("scoop arm64 hash = %q", scoop.Architecture["arm64"].Hash)
	}
	if !strings.Contains(scoop.Autoupdate.Architecture["64bit"].URL, "/v$version/arduino-mcp_$version_windows_amd64.zip") {
		t.Errorf("scoop autoupdate 64bit url = %q", scoop.Autoupdate.Architecture["64bit"].URL)
	}
	if scoop.Autoupdate.Hash.URL != "$baseurl/checksums.txt" {
		t.Errorf("scoop autoupdate hash.url = %q", scoop.Autoupdate.Hash.URL)
	}
	if !strings.Contains(string(scoopBytes), "\n  \"version\": \"2.0.0\"") {
		t.Errorf("scoop json does not appear to be 2-space indented:\n%s", string(scoopBytes))
	}

	// 2. Validate Homebrew formula.
	brewBytes, err := os.ReadFile(filepath.Join(out1, "homebrew", "arduino-mcp.rb"))
	if err != nil {
		t.Fatalf("read homebrew formula: %v", err)
	}
	brew := string(brewBytes)
	for _, want := range []string{
		"class ArduinoMcp < Formula",
		`homepage "https://github.com/` + DefaultRepo + `"`,
		`version "2.0.0"`,
		`license "MIT"`,
		"on_macos do",
		"on_linux do",
		"on_arm do",
		"on_intel do",
		`sha256 "` + hashes["arduino-mcp_2.0.0_darwin_arm64.tar.gz"] + `"`,
		`sha256 "` + hashes["arduino-mcp_2.0.0_darwin_amd64.tar.gz"] + `"`,
		`sha256 "` + hashes["arduino-mcp_2.0.0_linux_arm64.tar.gz"] + `"`,
		`sha256 "` + hashes["arduino-mcp_2.0.0_linux_amd64.tar.gz"] + `"`,
		`bin.install "arduino-mcp"`,
		`assert_match version.to_s, shell_output("#{bin}/arduino-mcp --version")`,
	} {
		if !strings.Contains(brew, want) {
			t.Errorf("homebrew formula missing %q\n---\n%s", want, brew)
		}
	}

	// 3. Validate Winget 1.6.0 3-file YAML manifests.
	verBytes, err := os.ReadFile(filepath.Join(out1, "winget", DefaultWingetID+".yaml"))
	if err != nil {
		t.Fatalf("read winget version yaml: %v", err)
	}
	verYAML := string(verBytes)
	for _, want := range []string{
		"# yaml-language-server: $schema=https://aka.ms/winget-manifest.version.1.6.0.schema.json",
		"PackageIdentifier: " + DefaultWingetID,
		"PackageVersion: 2.0.0",
		"DefaultLocale: en-US",
		"ManifestType: version",
		"ManifestVersion: 1.6.0",
	} {
		if !strings.Contains(verYAML, want) {
			t.Errorf("winget version yaml missing %q", want)
		}
	}

	instBytes, err := os.ReadFile(filepath.Join(out1, "winget", DefaultWingetID+".installer.yaml"))
	if err != nil {
		t.Fatalf("read winget installer yaml: %v", err)
	}
	instYAML := string(instBytes)
	for _, want := range []string{
		"# yaml-language-server: $schema=https://aka.ms/winget-manifest.installer.1.6.0.schema.json",
		"InstallerType: zip",
		"NestedInstallerType: portable",
		"RelativeFilePath: arduino-mcp.exe",
		"PortableCommandAlias: arduino-mcp",
		"Architecture: x64",
		"InstallerSha256: " + strings.ToUpper(hashes["arduino-mcp_2.0.0_windows_amd64.zip"]),
		"Architecture: arm64",
		"InstallerSha256: " + strings.ToUpper(hashes["arduino-mcp_2.0.0_windows_arm64.zip"]),
		"ManifestType: installer",
		"ManifestVersion: 1.6.0",
	} {
		if !strings.Contains(instYAML, want) {
			t.Errorf("winget installer yaml missing %q\n---\n%s", want, instYAML)
		}
	}

	locBytes, err := os.ReadFile(filepath.Join(out1, "winget", DefaultWingetID+".locale.en-US.yaml"))
	if err != nil {
		t.Fatalf("read winget locale yaml: %v", err)
	}
	locYAML := string(locBytes)
	for _, want := range []string{
		"# yaml-language-server: $schema=https://aka.ms/winget-manifest.defaultLocale.1.6.0.schema.json",
		"PackageIdentifier: " + DefaultWingetID,
		"PackageVersion: 2.0.0",
		"PackageLocale: en-US",
		"PackageName: Arduino MCP",
		"License: MIT",
		"ManifestType: defaultLocale",
		"ManifestVersion: 1.6.0",
	} {
		if !strings.Contains(locYAML, want) {
			t.Errorf("winget locale yaml missing %q", want)
		}
	}
}
