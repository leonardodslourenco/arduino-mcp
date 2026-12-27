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
