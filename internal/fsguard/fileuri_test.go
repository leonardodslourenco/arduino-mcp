package fsguard

import (
	"runtime"
	"testing"

	"github.com/leonardodslourenco/arduino-mcp/internal/domain"
)

func TestParseFileURI_UnixVectors(t *testing.T) {
	cases := []struct {
		name    string
		uri     string
		want    string
		wantErr bool
	}{
		{name: "simple path", uri: "file:///tmp/sketches", want: "/tmp/sketches"},
		{name: "uppercase scheme and localhost", uri: "FILE://LOCALHOST/tmp/sketches", want: "/tmp/sketches"},
		{name: "trailing slash cleaned", uri: "file:///tmp/sketches/", want: "/tmp/sketches"},
		{name: "spaces and utf8 decoded", uri: "file:///tmp/my%20sketches/caf%C3%A9", want: "/tmp/my sketches/café"},
		{name: "double encoding not double decoded", uri: "file:///tmp/a%2520b", want: "/tmp/a%20b"},
		{name: "empty rejected", uri: "", wantErr: true},
		{name: "raw control char rejected", uri: "file:///tmp/a\x00b", wantErr: true},
		{name: "http scheme rejected", uri: "http://localhost/tmp/sketches", wantErr: true},
		{name: "opaque single slash rejected", uri: "file:/tmp/sketches", wantErr: true},
		{name: "opaque relative rejected", uri: "file:sketches", wantErr: true},
		{name: "raw hash fragment rejected", uri: "file:///tmp/sketches#frag", wantErr: true},
		{name: "trailing empty hash rejected", uri: "file:///tmp/sketches#", wantErr: true},
		{name: "query rejected", uri: "file:///tmp/sketches?a=1", wantErr: true},
		{name: "empty force query rejected", uri: "file:///tmp/sketches?", wantErr: true},
		{name: "userinfo rejected", uri: "file://user@localhost/tmp/sketches", wantErr: true},
		{name: "remote host rejected", uri: "file://example.com/tmp/sketches", wantErr: true},
		{name: "unc host rejected", uri: "file://server/share/sketches", wantErr: true},
		{name: "encoded nul rejected", uri: "file:///tmp/sketches%00evil", wantErr: true},
		{name: "encoded lf rejected", uri: "file:///tmp/sketches%0A", wantErr: true},
		{name: "encoded cr rejected", uri: "file:///tmp/sketches%0D", wantErr: true},
		{name: "encoded unit sep rejected", uri: "file:///tmp/sketches%1F", wantErr: true},
		{name: "encoded del rejected", uri: "file:///tmp/sketches%7F", wantErr: true},
		{name: "four slash unc rejected", uri: "file:////server/share/sketches", wantErr: true},
		{name: "encoded backslash unc rejected", uri: "file:///%5C%5Cserver/share", wantErr: true},
		{name: "nt device prefix rejected", uri: "file:///%5C??%5CC:/Windows", wantErr: true},
		{name: "empty path rejected", uri: "file://", wantErr: true},
		{name: "bare unix root rejected", uri: "file:///", wantErr: true},
		{name: "bare unix root via dotdot rejected", uri: "file:///tmp/..", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseFileURI(tc.uri, false)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseFileURI(%q, false) = %q, want error", tc.uri, got)
				}
				if !domain.IsCode(err, domain.ErrValidation) {
					t.Fatalf("parseFileURI(%q, false) error code = %v, want ErrValidation", tc.uri, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseFileURI(%q, false) unexpected error: %v", tc.uri, err)
			}
			if got != tc.want {
				t.Fatalf("parseFileURI(%q, false) = %q, want %q", tc.uri, got, tc.want)
			}
		})
	}
}

func TestParseFileURI_WindowsVectors(t *testing.T) {
	cases := []struct {
		name    string
		uri     string
		want    string
		wantErr bool
	}{
		{name: "standard drive path", uri: "file:///C:/Users/dev/Arduino", want: `C:\Users\dev\Arduino`},
		{name: "lowercase drive and localhost", uri: "file://localhost/c:/Users/dev/Arduino/", want: `c:\Users\dev\Arduino`},
		{name: "encoded colon", uri: "file:///C%3A/Users/dev/Arduino", want: `C:\Users\dev\Arduino`},
		{name: "spaces and utf8", uri: "file:///C:/Users/dev/My%20Sketches/caf%C3%A9", want: `C:\Users\dev\My Sketches\café`},
		{name: "double encoding preserved", uri: "file:///C:/Users/dev/a%2520b", want: `C:\Users\dev\a%20b`},
		{name: "drive root with slash rejected", uri: "file:///C:/", wantErr: true},
		{name: "drive root without slash rejected", uri: "file:///C:", wantErr: true},
		{name: "drive root via dotdot rejected", uri: "file:///C:/Users/..", wantErr: true},
		{name: "drive relative rejected", uri: "file:///C:foo/bar", wantErr: true},
		{name: "unc host rejected", uri: "file://server/share/Arduino", wantErr: true},
		{name: "four slash unc rejected", uri: "file:////server/share/Arduino", wantErr: true},
		{name: "encoded backslash unc rejected", uri: "file:///%5C%5Cserver/share", wantErr: true},
		{name: "device path rejected", uri: "file:///%5C%5C.%5CCOM5", wantErr: true},
		{name: "nt prefix rejected", uri: "file:///%5C??%5CC:/Windows", wantErr: true},
		{name: "remote host rejected", uri: "file://evil.local/C:/Users/dev", wantErr: true},
		{name: "bare slash rejected", uri: "file:///", wantErr: true},
		{name: "encoded nul rejected", uri: "file:///C:/Users/dev%00/x", wantErr: true},
		{name: "trailing hash rejected", uri: "file:///C:/Users/dev#", wantErr: true},
		{name: "query rejected", uri: "file:///C:/Users/dev?x=1", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseFileURI(tc.uri, true)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseFileURI(%q, true) = %q, want error", tc.uri, got)
				}
				if !domain.IsCode(err, domain.ErrValidation) {
					t.Fatalf("parseFileURI(%q, true) error code = %v, want ErrValidation", tc.uri, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseFileURI(%q, true) unexpected error: %v", tc.uri, err)
			}
			if got != tc.want {
				t.Fatalf("parseFileURI(%q, true) = %q, want %q", tc.uri, got, tc.want)
			}
		})
	}
}

func TestIsBareFilesystemRootPath(t *testing.T) {
	if !isBareFilesystemRootPath("/", false) {
		t.Error("expected / to be bare root on Unix")
	}
	if isBareFilesystemRootPath("/tmp", false) {
		t.Error("did not expect /tmp to be bare root on Unix")
	}
	for _, root := range []string{`C:\`, "C:/", "C:", `d:\`, `\`} {
		if !isBareFilesystemRootPath(root, true) {
			t.Errorf("expected %q to be bare root on Windows", root)
		}
	}
	if isBareFilesystemRootPath(`C:\Users`, true) {
		t.Error(`did not expect C:\Users to be bare root on Windows`)
	}
	// Verify exported wrapper compiles and matches current OS.
	if runtime.GOOS == "windows" {
		if _, err := ParseFileURI("file:///C:/Users/dev/Arduino"); err != nil {
			t.Fatalf("ParseFileURI failed on windows: %v", err)
		}
	} else {
		if _, err := ParseFileURI("file:///tmp/arduino"); err != nil {
			t.Fatalf("ParseFileURI failed on unix: %v", err)
		}
	}
}

func TestFormatFileURI_UnixVectorsAndRoundTrip(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		want    string
		wantErr bool
	}{
		{name: "simple path", path: "/tmp/sketches/blink.ino", want: "file:///tmp/sketches/blink.ino"},
		{name: "trailing slash cleaned", path: "/tmp/sketches/", want: "file:///tmp/sketches"},
		{name: "dotdot cleaned", path: "/tmp/a/../sketches/blink.ino", want: "file:///tmp/sketches/blink.ino"},
		{name: "spaces and utf8 encoded", path: "/tmp/my sketches/café.ino", want: "file:///tmp/my%20sketches/caf%C3%A9.ino"},
		{name: "hash query percent encoded safely", path: "/tmp/a#1/b?2/c%20d.ino", want: "file:///tmp/a%231/b%3F2/c%2520d.ino"},
		{name: "empty rejected", path: "", wantErr: true},
		{name: "relative rejected", path: "sketches/blink.ino", wantErr: true},
		{name: "dot relative rejected", path: "./blink.ino", wantErr: true},
		{name: "nul char rejected", path: "/tmp/a\x00b.ino", wantErr: true},
		{name: "control char rejected", path: "/tmp/a\nb.ino", wantErr: true},
		{name: "del char rejected", path: "/tmp/a\x7fb.ino", wantErr: true},
		{name: "bare unix root rejected", path: "/", wantErr: true},
		{name: "bare unix root via dotdot rejected", path: "/tmp/..", wantErr: true},
		{name: "double slash unc rejected", path: "//server/share/file.ino", wantErr: true},
		{name: "nt device prefix rejected", path: `\??\C:\Windows\foo`, wantErr: true},
		{name: "win device prefix rejected", path: `\\.\COM5`, wantErr: true},
		{name: "win extended prefix rejected", path: `\\?\C:\foo\bar.ino`, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := formatFileURI(tc.path, false)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("formatFileURI(%q, false) = %q, want error", tc.path, got)
				}
				if !domain.IsCode(err, domain.ErrValidation) {
					t.Fatalf("formatFileURI(%q, false) error code = %v, want ErrValidation", tc.path, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("formatFileURI(%q, false) unexpected error: %v", tc.path, err)
			}
			if got != tc.want {
				t.Fatalf("formatFileURI(%q, false) = %q, want %q", tc.path, got, tc.want)
			}
			roundTrip, err := parseFileURI(got, false)
			if err != nil {
				t.Fatalf("parseFileURI(%q, false) round-trip error: %v", got, err)
			}
			wantClean := cleanURIPath(tc.path, false)
			if roundTrip != wantClean {
				t.Fatalf("round-trip = %q, want %q", roundTrip, wantClean)
			}
		})
	}
}

func TestFormatFileURI_WindowsVectorsAndRoundTrip(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		want    string
		wantErr bool
	}{
		{name: "standard drive path", path: `C:\Users\dev\Arduino\blink.ino`, want: "file:///C:/Users/dev/Arduino/blink.ino"},
		{name: "forward slashes accepted", path: "C:/Users/dev/Arduino/blink.ino", want: "file:///C:/Users/dev/Arduino/blink.ino"},
		{name: "lowercase drive preserved", path: `c:\Users\dev\Arduino\`, want: "file:///c:/Users/dev/Arduino"},
		{name: "spaces utf8 and reserved uri chars", path: `C:\Users\My Sketches\café#1\a?b%20c.ino`, want: "file:///C:/Users/My%20Sketches/caf%C3%A9%231/a%3Fb%2520c.ino"},
		{name: "dotdot cleaned", path: `C:\Users\dev\..\prod\blink.ino`, want: "file:///C:/Users/prod/blink.ino"},
		{name: "empty rejected", path: "", wantErr: true},
		{name: "relative rejected", path: `Users\dev\blink.ino`, wantErr: true},
		{name: "rooted without drive rejected", path: `\Users\dev\blink.ino`, wantErr: true},
		{name: "drive relative rejected", path: `C:Users\dev\blink.ino`, wantErr: true},
		{name: "bare drive root backslash rejected", path: `C:\`, wantErr: true},
		{name: "bare drive root slash rejected", path: "C:/", wantErr: true},
		{name: "bare drive root no slash rejected", path: "C:", wantErr: true},
		{name: "bare drive root via dotdot rejected", path: `C:\Users\..`, wantErr: true},
		{name: "unc path rejected", path: `\\server\share\blink.ino`, wantErr: true},
		{name: "unc forward slash rejected", path: "//server/share/blink.ino", wantErr: true},
		{name: "device path rejected", path: `\\.\COM5`, wantErr: true},
		{name: "extended device path rejected", path: `\\?\C:\Users\dev\blink.ino`, wantErr: true},
		{name: "nt prefix rejected", path: `\??\C:\Windows\foo`, wantErr: true},
		{name: "ads colon rejected", path: `C:\Users\dev\blink.ino:stream`, wantErr: true},
		{name: "nul char rejected", path: "C:\\Users\\dev\\a\x00b.ino", wantErr: true},
		{name: "control char rejected", path: "C:\\Users\\dev\\a\rb.ino", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := formatFileURI(tc.path, true)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("formatFileURI(%q, true) = %q, want error", tc.path, got)
				}
				if !domain.IsCode(err, domain.ErrValidation) {
					t.Fatalf("formatFileURI(%q, true) error code = %v, want ErrValidation", tc.path, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("formatFileURI(%q, true) unexpected error: %v", tc.path, err)
			}
			if got != tc.want {
				t.Fatalf("formatFileURI(%q, true) = %q, want %q", tc.path, got, tc.want)
			}
			roundTrip, err := parseFileURI(got, true)
			if err != nil {
				t.Fatalf("parseFileURI(%q, true) round-trip error: %v", got, err)
			}
			wantClean := cleanURIPath(tc.path, true)
			if roundTrip != wantClean {
				t.Fatalf("round-trip = %q, want %q", roundTrip, wantClean)
			}
		})
	}

	// Verify exported wrapper compiles and round-trips on current OS.
	var sample string
	if runtime.GOOS == "windows" {
		sample = `C:\Users\dev\Arduino\blink.ino`
	} else {
		sample = "/tmp/arduino/blink.ino"
	}
	uri, err := FormatFileURI(sample)
	if err != nil {
		t.Fatalf("FormatFileURI(%q) error = %v", sample, err)
	}
	got, err := ParseFileURI(uri)
	if err != nil {
		t.Fatalf("ParseFileURI(%q) error = %v", uri, err)
	}
	if got != sample {
		t.Fatalf("FormatFileURI/ParseFileURI round-trip = %q, want %q", got, sample)
	}
}
