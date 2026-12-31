package releasegen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// DefaultRepo is the default GitHub repository slug used in release asset URLs.
	DefaultRepo = "leonardodslourenco/arduino-mcp"
	// DefaultWingetID is the default Winget PackageIdentifier.
	DefaultWingetID = "LeonardoLourenco.ArduinoMCP"

	defaultDescription = "Lightweight Go MCP server for arduino-cli diagnostics, builds, serial monitoring, and ESP32/ESP8266 crash decoding."
	defaultPublisher   = "Leonardo Lourenco"
	maxChecksumsBytes  = 1 << 20 // 1 MiB
	wingetSchemaVer    = "1.6.0"
)

var (
	checksumLineRe = regexp.MustCompile(`^([0-9a-fA-F]{64}) [ *](.+)$`)
	versionRe      = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$`)
	tagRe          = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$`)
	repoRe         = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	wingetIDRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*\.[A-Za-z0-9][A-Za-z0-9.-]*$`)
)

// Config configures package-manager manifest generation from a release checksums file.
type Config struct {
	Version       string
	Tag           string
	Repo          string
	WingetID      string
	ChecksumsPath string
	OutDir        string
}

type releaseAssets struct {
	winAMD64    string
	winARM64    string
	linuxAMD64  string
	linuxARM64  string
	darwinAMD64 string
	darwinARM64 string
}

type resolvedConfig struct {
	version       string
	tag           string
	repo          string
	wingetID      string
	checksumsPath string
	outDir        string
}

// ParseChecksums parses standard sha256sum output lines ("<hash>  <name>" or "<hash> *<name>").
// Reads are bounded to 1 MiB, hashes are normalized to lowercase, and duplicate or unsafe filenames are rejected.
func ParseChecksums(r io.Reader) (map[string]string, error) {
	if r == nil {
		return nil, fmt.Errorf("checksums reader is nil")
	}

	raw, err := io.ReadAll(io.LimitReader(r, maxChecksumsBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read checksums: %w", err)
	}
	if len(raw) > maxChecksumsBytes {
		return nil, fmt.Errorf("checksums input exceeds maximum size of %d bytes", maxChecksumsBytes)
	}

	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	out := make(map[string]string, len(lines))

	for i, line := range lines {
		if line == "" {
			continue
		}
		m := checksumLineRe.FindStringSubmatch(line)
		if len(m) != 3 {
			return nil, fmt.Errorf("invalid checksum line %d", i+1)
		}
		hash := strings.ToLower(m[1])
		name := m[2]
		if err := validateArchiveFilename(name); err != nil {
			return nil, fmt.Errorf("invalid checksum filename on line %d: %w", i+1, err)
		}
		if _, exists := out[name]; exists {
			return nil, fmt.Errorf("duplicate checksum entry for %q on line %d", name, i+1)
		}
		out[name] = hash
	}

	return out, nil
}

// Generate validates cfg, parses ChecksumsPath, verifies all 6 release archives are present,
// and writes deterministic LF-terminated manifests for Scoop, Homebrew, and Winget 1.6.0.
// It returns the written file paths in deterministic order.
func Generate(cfg Config) ([]string, error) {
	rc, err := validateConfig(cfg)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(rc.checksumsPath)
	if err != nil {
		return nil, fmt.Errorf("open checksums %q: %w", rc.checksumsPath, err)
	}
	defer f.Close()

	sums, err := ParseChecksums(f)
	if err != nil {
		return nil, err
	}

	assets := releaseAssets{
		winAMD64:    archiveName(rc.version, "windows", "amd64", ".zip"),
		winARM64:    archiveName(rc.version, "windows", "arm64", ".zip"),
		linuxAMD64:  archiveName(rc.version, "linux", "amd64", ".tar.gz"),
		linuxARM64:  archiveName(rc.version, "linux", "arm64", ".tar.gz"),
		darwinAMD64: archiveName(rc.version, "darwin", "amd64", ".tar.gz"),
		darwinARM64: archiveName(rc.version, "darwin", "arm64", ".tar.gz"),
	}
	required := []string{
		assets.winAMD64,
		assets.winARM64,
		assets.linuxAMD64,
		assets.linuxARM64,
		assets.darwinAMD64,
		assets.darwinARM64,
	}
	for _, name := range required {
		if _, ok := sums[name]; !ok {
			return nil, fmt.Errorf("checksums file missing required archive %q", name)
		}
	}

	scoopBytes, err := renderScoop(rc, assets, sums)
	if err != nil {
		return nil, fmt.Errorf("render scoop manifest: %w", err)
	}
	brewBytes := renderHomebrew(rc, assets, sums)
	wingetVerBytes := renderWingetVersion(rc)
	wingetInstBytes := renderWingetInstaller(rc, assets, sums)
	wingetLocaleBytes := renderWingetLocale(rc)

	type outputFile struct {
		path string
		data []byte
	}
	outputs := []outputFile{
		{path: filepath.Join(rc.outDir, "scoop", "arduino-mcp.json"), data: scoopBytes},
		{path: filepath.Join(rc.outDir, "homebrew", "arduino-mcp.rb"), data: brewBytes},
		{path: filepath.Join(rc.outDir, "winget", rc.wingetID+".yaml"), data: wingetVerBytes},
		{path: filepath.Join(rc.outDir, "winget", rc.wingetID+".installer.yaml"), data: wingetInstBytes},
		{path: filepath.Join(rc.outDir, "winget", rc.wingetID+".locale.en-US.yaml"), data: wingetLocaleBytes},
	}

	written := make([]string, 0, len(outputs))
	for _, out := range outputs {
		if err := os.MkdirAll(filepath.Dir(out.path), 0o755); err != nil {
			return nil, fmt.Errorf("create directory for %q: %w", out.path, err)
		}
		if err := os.WriteFile(out.path, out.data, 0o644); err != nil {
			return nil, fmt.Errorf("write %q: %w", out.path, err)
		}
		written = append(written, out.path)
	}

	return written, nil
}

func validateConfig(cfg Config) (resolvedConfig, error) {
	rawVer := strings.TrimSpace(cfg.Version)
	normVer := strings.TrimPrefix(rawVer, "v")
	if !versionRe.MatchString(normVer) {
		return resolvedConfig{}, fmt.Errorf("invalid version %q: expected SemVer like 2.0.0 or v2.0.0", cfg.Version)
	}

	tag := strings.TrimSpace(cfg.Tag)
	if tag == "" {
		tag = "v" + normVer
	}
	if !tagRe.MatchString(tag) {
		return resolvedConfig{}, fmt.Errorf("invalid tag %q: expected v-prefixed SemVer like v2.0.0", cfg.Tag)
	}
	if strings.TrimPrefix(tag, "v") != normVer {
		return resolvedConfig{}, fmt.Errorf("tag %q does not match version %q", tag, normVer)
	}

	repo := strings.TrimSpace(cfg.Repo)
	if repo == "" {
		repo = DefaultRepo
	}
	if !repoRe.MatchString(repo) || strings.Contains(repo, "..") {
		return resolvedConfig{}, fmt.Errorf("invalid repo %q: expected owner/name", cfg.Repo)
	}

	wingetID := strings.TrimSpace(cfg.WingetID)
	if wingetID == "" {
		wingetID = DefaultWingetID
	}
	if !wingetIDRe.MatchString(wingetID) || strings.Contains(wingetID, "..") || hasControlChars(wingetID) {
		return resolvedConfig{}, fmt.Errorf("invalid winget ID %q", cfg.WingetID)
	}

	checksumsPath := strings.TrimSpace(cfg.ChecksumsPath)
	if checksumsPath == "" || hasControlChars(checksumsPath) {
		return resolvedConfig{}, fmt.Errorf("checksums path must be non-empty and free of control characters")
	}

	outDir := strings.TrimSpace(cfg.OutDir)
	if outDir == "" || hasControlChars(outDir) {
		return resolvedConfig{}, fmt.Errorf("output directory must be non-empty and free of control characters")
	}

	return resolvedConfig{
		version:       normVer,
		tag:           tag,
		repo:          repo,
		wingetID:      wingetID,
		checksumsPath: checksumsPath,
		outDir:        outDir,
	}, nil
}

func validateArchiveFilename(name string) error {
	if name == "" || strings.TrimSpace(name) == "" {
		return fmt.Errorf("filename is empty")
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return fmt.Errorf("filename %q must not contain path separators or traversal sequences", name)
	}
	if strings.ContainsAny(name, " \t") {
		return fmt.Errorf("filename %q must not contain whitespace", name)
	}
	if hasControlChars(name) {
		return fmt.Errorf("filename %q must not contain control characters", name)
	}
	return nil
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func archiveName(version, goos, goarch, ext string) string {
	return fmt.Sprintf("arduino-mcp_%s_%s_%s%s", version, goos, goarch, ext)
}

func releaseAssetURL(repo, tag, file string) string {
	return fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", repo, tag, file)
}

func repoURL(repo string) string {
	return "https://github.com/" + repo
}

func escapeRubyString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `#{`, `\#{`, "\n", `\n`, "\r", `\r`)
	return r.Replace(s)
}

type scoopArchEntry struct {
	URL  string `json:"url"`
	Hash string `json:"hash"`
}

type scoopAutoArchEntry struct {
	URL string `json:"url"`
}

type scoopManifest struct {
	Version      string                    `json:"version"`
	Description  string                    `json:"description"`
	Homepage     string                    `json:"homepage"`
	License      string                    `json:"license"`
	Architecture map[string]scoopArchEntry `json:"architecture"`
	Bin          string                    `json:"bin"`
	Checkver     struct {
		GitHub string `json:"github"`
	} `json:"checkver"`
	Autoupdate struct {
		Architecture map[string]scoopAutoArchEntry `json:"architecture"`
		Hash         struct {
			URL string `json:"url"`
		} `json:"hash"`
	} `json:"autoupdate"`
}

func renderScoop(rc resolvedConfig, assets releaseAssets, sums map[string]string) ([]byte, error) {
	hp := repoURL(rc.repo)
	var m scoopManifest
	m.Version = rc.version
	m.Description = defaultDescription
	m.Homepage = hp
	m.License = "MIT"
	m.Architecture = map[string]scoopArchEntry{
		"64bit": {
			URL:  releaseAssetURL(rc.repo, rc.tag, assets.winAMD64),
			Hash: sums[assets.winAMD64],
		},
		"arm64": {
			URL:  releaseAssetURL(rc.repo, rc.tag, assets.winARM64),
			Hash: sums[assets.winARM64],
		},
	}
	m.Bin = "arduino-mcp.exe"
	m.Checkver.GitHub = hp
	m.Autoupdate.Architecture = map[string]scoopAutoArchEntry{
		"64bit": {
			URL: fmt.Sprintf("https://github.com/%s/releases/download/v$version/arduino-mcp_$version_windows_amd64.zip", rc.repo),
		},
		"arm64": {
			URL: fmt.Sprintf("https://github.com/%s/releases/download/v$version/arduino-mcp_$version_windows_arm64.zip", rc.repo),
		},
	}
	m.Autoupdate.Hash.URL = "$baseurl/checksums.txt"

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func renderHomebrew(rc resolvedConfig, assets releaseAssets, sums map[string]string) []byte {
	hp := escapeRubyString(repoURL(rc.repo))
	var b strings.Builder
	b.WriteString("class ArduinoMcp < Formula\n")
	fmt.Fprintf(&b, "  desc \"%s\"\n", escapeRubyString(defaultDescription))
	fmt.Fprintf(&b, "  homepage \"%s\"\n", hp)
	fmt.Fprintf(&b, "  version \"%s\"\n", escapeRubyString(rc.version))
	b.WriteString("  license \"MIT\"\n\n")

	b.WriteString("  on_macos do\n")
	b.WriteString("    on_arm do\n")
	fmt.Fprintf(&b, "      url \"%s\"\n", escapeRubyString(releaseAssetURL(rc.repo, rc.tag, assets.darwinARM64)))
	fmt.Fprintf(&b, "      sha256 \"%s\"\n", sums[assets.darwinARM64])
	b.WriteString("    end\n")
	b.WriteString("    on_intel do\n")
	fmt.Fprintf(&b, "      url \"%s\"\n", escapeRubyString(releaseAssetURL(rc.repo, rc.tag, assets.darwinAMD64)))
	fmt.Fprintf(&b, "      sha256 \"%s\"\n", sums[assets.darwinAMD64])
	b.WriteString("    end\n")
	b.WriteString("  end\n\n")

	b.WriteString("  on_linux do\n")
	b.WriteString("    on_arm do\n")
	fmt.Fprintf(&b, "      url \"%s\"\n", escapeRubyString(releaseAssetURL(rc.repo, rc.tag, assets.linuxARM64)))
	fmt.Fprintf(&b, "      sha256 \"%s\"\n", sums[assets.linuxARM64])
	b.WriteString("    end\n")
	b.WriteString("    on_intel do\n")
	fmt.Fprintf(&b, "      url \"%s\"\n", escapeRubyString(releaseAssetURL(rc.repo, rc.tag, assets.linuxAMD64)))
	fmt.Fprintf(&b, "      sha256 \"%s\"\n", sums[assets.linuxAMD64])
	b.WriteString("    end\n")
	b.WriteString("  end\n\n")

	b.WriteString("  def install\n")
	b.WriteString("    bin.install \"arduino-mcp\"\n")
	b.WriteString("  end\n\n")

	b.WriteString("  test do\n")
	b.WriteString("    assert_match version.to_s, shell_output(\"#{bin}/arduino-mcp --version\")\n")
	b.WriteString("  end\n")
	b.WriteString("end\n")
	return []byte(b.String())
}

func renderWingetVersion(rc resolvedConfig) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# yaml-language-server: $schema=https://aka.ms/winget-manifest.version.%s.schema.json\n", wingetSchemaVer)
	fmt.Fprintf(&b, "PackageIdentifier: %s\n", rc.wingetID)
	fmt.Fprintf(&b, "PackageVersion: %s\n", rc.version)
	b.WriteString("DefaultLocale: en-US\n")
	b.WriteString("ManifestType: version\n")
	fmt.Fprintf(&b, "ManifestVersion: %s\n", wingetSchemaVer)
	return []byte(b.String())
}

func renderWingetInstaller(rc resolvedConfig, assets releaseAssets, sums map[string]string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# yaml-language-server: $schema=https://aka.ms/winget-manifest.installer.%s.schema.json\n", wingetSchemaVer)
	fmt.Fprintf(&b, "PackageIdentifier: %s\n", rc.wingetID)
	fmt.Fprintf(&b, "PackageVersion: %s\n", rc.version)
	b.WriteString("InstallerType: zip\n")
	b.WriteString("NestedInstallerType: portable\n")
	b.WriteString("NestedInstallerFiles:\n")
	b.WriteString("  - RelativeFilePath: arduino-mcp.exe\n")
	b.WriteString("    PortableCommandAlias: arduino-mcp\n")
	b.WriteString("Installers:\n")
	b.WriteString("  - Architecture: x64\n")
	fmt.Fprintf(&b, "    InstallerUrl: %s\n", releaseAssetURL(rc.repo, rc.tag, assets.winAMD64))
	fmt.Fprintf(&b, "    InstallerSha256: %s\n", strings.ToUpper(sums[assets.winAMD64]))
	b.WriteString("  - Architecture: arm64\n")
	fmt.Fprintf(&b, "    InstallerUrl: %s\n", releaseAssetURL(rc.repo, rc.tag, assets.winARM64))
	fmt.Fprintf(&b, "    InstallerSha256: %s\n", strings.ToUpper(sums[assets.winARM64]))
	b.WriteString("ManifestType: installer\n")
	fmt.Fprintf(&b, "ManifestVersion: %s\n", wingetSchemaVer)
	return []byte(b.String())
}

func renderWingetLocale(rc resolvedConfig) []byte {
	hp := repoURL(rc.repo)
	licenseURL := fmt.Sprintf("https://github.com/%s/blob/%s/LICENSE", rc.repo, rc.tag)
	var b strings.Builder
	fmt.Fprintf(&b, "# yaml-language-server: $schema=https://aka.ms/winget-manifest.defaultLocale.%s.schema.json\n", wingetSchemaVer)
	fmt.Fprintf(&b, "PackageIdentifier: %s\n", rc.wingetID)
	fmt.Fprintf(&b, "PackageVersion: %s\n", rc.version)
	b.WriteString("PackageLocale: en-US\n")
	fmt.Fprintf(&b, "Publisher: %s\n", defaultPublisher)
	fmt.Fprintf(&b, "PublisherUrl: %s\n", hp)
	b.WriteString("PackageName: Arduino MCP\n")
	fmt.Fprintf(&b, "PackageUrl: %s\n", hp)
	b.WriteString("License: MIT\n")
	fmt.Fprintf(&b, "LicenseUrl: %s\n", licenseURL)
	fmt.Fprintf(&b, "ShortDescription: %s\n", defaultDescription)
	b.WriteString("Tags:\n")
	b.WriteString("  - arduino\n")
	b.WriteString("  - arduino-cli\n")
	b.WriteString("  - esp32\n")
	b.WriteString("  - esp8266\n")
	b.WriteString("  - mcp\n")
	b.WriteString("  - embedded\n")
	b.WriteString("ManifestType: defaultLocale\n")
	fmt.Fprintf(&b, "ManifestVersion: %s\n", wingetSchemaVer)
	return []byte(b.String())
}
