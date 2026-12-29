package webui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

func TestEmbeddedProvider(t *testing.T) {
	p := EmbeddedProvider()
	if p.Source() != SourceEmbedded {
		t.Fatalf("Source() = %q, want %q", p.Source(), SourceEmbedded)
	}
	html, err := p.ReadWorkbenchHTML(context.Background())
	if err != nil {
		t.Fatalf("ReadWorkbenchHTML() error = %v", err)
	}
	if len(html) == 0 {
		t.Fatal("embedded HTML must be non-empty")
	}
	if len(html) > MaxHTMLBytes {
		t.Fatalf("embedded HTML size %d exceeds MaxHTMLBytes %d", len(html), MaxHTMLBytes)
	}
	if !utf8.ValidString(html) {
		t.Fatal("embedded HTML must be valid UTF-8")
	}
	if p.Size() != len(html) {
		t.Fatalf("Size() = %d, want %d", p.Size(), len(html))
	}

	// Empty override returns embedded provider.
	p2, err := NewProvider("   ")
	if err != nil {
		t.Fatalf("NewProvider(blank) error = %v", err)
	}
	if p2.Source() != SourceEmbedded {
		t.Fatalf("NewProvider(blank).Source() = %q, want %q", p2.Source(), SourceEmbedded)
	}

	// Canceled context must be respected.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.ReadWorkbenchHTML(ctx); err == nil {
		t.Fatal("expected error for canceled context")
	}
}

func TestNewProvider_OverrideValidAndReread(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "custom.html")
	v1 := "<!doctype html><html><body>v1</body></html>"
	if err := os.WriteFile(path, []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}

	p, err := NewProvider(path)
	if err != nil {
		t.Fatalf("NewProvider(valid) error = %v", err)
	}
	if p.Source() != SourceOverride {
		t.Fatalf("Source() = %q, want %q", p.Source(), SourceOverride)
	}
	if p.Size() != len(v1) {
		t.Fatalf("Size() = %d, want %d", p.Size(), len(v1))
	}
	got1, err := p.ReadWorkbenchHTML(context.Background())
	if err != nil || got1 != v1 {
		t.Fatalf("ReadWorkbenchHTML(v1) = (%q, %v), want (%q, nil)", got1, err, v1)
	}

	// Re-validation on every read: modifying to invalid UTF-8 fails subsequent reads.
	if err := os.WriteFile(path, []byte{0xff, 0xfe, 0xfd}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ReadWorkbenchHTML(context.Background()); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("ReadWorkbenchHTML(invalid utf8) err = %v, want ErrValidation", err)
	}

	// Replacing with valid .htm content works too.
	htmPath := filepath.Join(dir, "alt.HTM")
	v2 := "<!doctype html><html><body>v2</body></html>"
	if err := os.WriteFile(htmPath, []byte(v2), 0o644); err != nil {
		t.Fatal(err)
	}
	pHtm, err := NewProvider(htmPath)
	if err != nil {
		t.Fatalf("NewProvider(.HTM) error = %v", err)
	}
	if got, err := pHtm.ReadWorkbenchHTML(context.Background()); err != nil || got != v2 {
		t.Fatalf("ReadWorkbenchHTML(.HTM) = (%q, %v), want (%q, nil)", got, err, v2)
	}

	// Removing override file causes subsequent read to fail.
	if err := os.Remove(htmPath); err != nil {
		t.Fatal(err)
	}
	if _, err := pHtm.ReadWorkbenchHTML(context.Background()); err == nil {
		t.Fatal("expected error reading removed override file")
	}
}

func TestNewProvider_OverrideRejections(t *testing.T) {
	dir := t.TempDir()

	emptyFile := filepath.Join(dir, "empty.html")
	if err := os.WriteFile(emptyFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	badExt := filepath.Join(dir, "bad.txt")
	if err := os.WriteFile(badExt, []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	badUTF8 := filepath.Join(dir, "badutf8.html")
	if err := os.WriteFile(badUTF8, []byte{0x80, 0x81, 0x82}, 0o644); err != nil {
		t.Fatal(err)
	}
	dirHTML := filepath.Join(dir, "folder.html")
	if err := os.MkdirAll(dirHTML, 0o755); err != nil {
		t.Fatal(err)
	}
	bigFile := filepath.Join(dir, "big.html")
	f, err := os.Create(bigFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxHTMLBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	cases := []struct {
		name string
		path string
		code domain.ErrorCode
	}{
		{"http url", "http://example.com/workbench.html", domain.ErrValidation},
		{"https url", "https://example.com/workbench.html", domain.ErrValidation},
		{"file url", "file:///tmp/workbench.html", domain.ErrValidation},
		{"ftp url", "ftp://example.com/workbench.html", domain.ErrValidation},
		{"unc backslash", `\\server\share\workbench.html`, domain.ErrValidation},
		{"unc slash", "//server/share/workbench.html", domain.ErrValidation},
		{"win device path", `\\.\COM5\workbench.html`, domain.ErrValidation},
		{"win extended path", `\\?\C:\workbench.html`, domain.ErrValidation},
		{"nt prefix path", `\??\C:\workbench.html`, domain.ErrValidation},
		{"control char", filepath.Join(dir, "a\nb.html"), domain.ErrValidation},
		{"nul char", filepath.Join(dir, "a\x00b.html"), domain.ErrValidation},
		{"non-html ext", badExt, domain.ErrValidation},
		{"no ext", filepath.Join(dir, "workbench"), domain.ErrValidation},
		{"empty file", emptyFile, domain.ErrValidation},
		{"invalid utf8", badUTF8, domain.ErrValidation},
		{"directory with html ext", dirHTML, domain.ErrValidation},
		{"oversized file", bigFile, domain.ErrValidation},
		{"missing file", filepath.Join(dir, "missing.html"), domain.ErrValidation},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewProvider(tc.path); !domain.IsCode(err, tc.code) {
				t.Fatalf("NewProvider(%q) err = %v, want code %s", tc.path, err, tc.code)
			}
		})
	}

	// Windows ADS syntax rejected when tested via validateOverridePath(..., isWindows=true).
	if err := validateOverridePathSyntax(`C:\dir\workbench.html:ads`, true); !domain.IsCode(err, domain.ErrValidation) {
		t.Fatalf("validateOverridePathSyntax(ADS) err = %v, want ErrValidation", err)
	}
	if err := validateOverridePathSyntax(`C:\dir\workbench.html`, true); err != nil {
		t.Fatalf("validateOverridePathSyntax(valid win) unexpected err = %v", err)
	}

	// Symlink override rejected (best-effort on Windows without privilege).
	realTarget := filepath.Join(dir, "real.html")
	if err := os.WriteFile(realTarget, []byte("<html>ok</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link.html")
	if err := os.Symlink(realTarget, linkPath); err == nil {
		if _, err := NewProvider(linkPath); err == nil || (!domain.IsCode(err, domain.ErrWorkspaceEscape) && !domain.IsCode(err, domain.ErrValidation)) {
			t.Fatalf("NewProvider(symlink) err = %v, want ErrWorkspaceEscape or ErrValidation", err)
		}
		if _, err := NewProvider(linkPath); !strings.Contains(strings.ToLower(err.Error()), "symlink") && !strings.Contains(strings.ToLower(err.Error()), "reparse") {
			t.Fatalf("NewProvider(symlink) error message should mention symlink/reparse: %v", err)
		}
	}
}
