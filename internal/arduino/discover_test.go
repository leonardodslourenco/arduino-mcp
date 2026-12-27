package arduino

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"testing"
	"time"
)

type fakeFileInfo struct {
	name string
	mode fs.FileMode
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 1024 }
func (f fakeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeFileInfo) Sys() any           { return nil }

func makeStatFn(files map[string]fs.FileMode) func(string) (os.FileInfo, error) {
	return func(p string) (os.FileInfo, error) {
		mode, ok := files[p]
		if !ok {
			return nil, os.ErrNotExist
		}
		return fakeFileInfo{name: p, mode: mode}, nil
	}
}

func makeGetenv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDiscoverCLI_EnvOverridesEverything(t *testing.T) {
	got := discoverCLI(
		"  /opt/custom/arduino-cli  ",
		"linux",
		makeGetenv(map[string]string{"HOME": "/home/dev"}),
		func(string) (string, error) { return "/usr/bin/arduino-cli", nil },
		makeStatFn(map[string]fs.FileMode{"/usr/bin/arduino-cli": 0o755}),
	)
	if got.Path != "/opt/custom/arduino-cli" || got.Source != CLISourceEnv {
		t.Fatalf("got %+v, want {Path:/opt/custom/arduino-cli Source:env}", got)
	}
}

func TestDiscoverCLI_PATHPrecedenceAndValidation(t *testing.T) {
	t.Run("accepts valid regular executable on PATH", func(t *testing.T) {
		got := discoverCLI(
			"",
			"linux",
			makeGetenv(map[string]string{"HOME": "/home/dev"}),
			func(string) (string, error) { return "/usr/local/bin/arduino-cli", nil },
			makeStatFn(map[string]fs.FileMode{
				"/usr/local/bin/arduino-cli":                                       0o755,
				"/opt/arduino-ide/resources/app/lib/backend/resources/arduino-cli": 0o755,
			}),
		)
		if got.Path != "/usr/local/bin/arduino-cli" || got.Source != CLISourcePath {
			t.Fatalf("got %+v, want path source", got)
		}
	})

	t.Run("skips non-executable on unix and falls back to IDE", func(t *testing.T) {
		idePath := "/opt/arduino-ide/resources/app/lib/backend/resources/arduino-cli"
		got := discoverCLI(
			"",
			"linux",
			makeGetenv(map[string]string{"HOME": "/home/dev"}),
			func(string) (string, error) { return "/usr/bin/arduino-cli", nil },
			makeStatFn(map[string]fs.FileMode{
				"/usr/bin/arduino-cli": 0o644,
				idePath:                0o755,
			}),
		)
		if got.Path != idePath || got.Source != CLISourceArduinoIDE {
			t.Fatalf("got %+v, want IDE %q", got, idePath)
		}
	})

	t.Run("skips directory on PATH and falls back to user_bin", func(t *testing.T) {
		userBin := "/home/dev/.local/bin/arduino-cli"
		got := discoverCLI(
			"",
			"linux",
			makeGetenv(map[string]string{"HOME": "/home/dev"}),
			func(string) (string, error) { return "/usr/bin/arduino-cli", nil },
			makeStatFn(map[string]fs.FileMode{
				"/usr/bin/arduino-cli": fs.ModeDir | 0o755,
				userBin:                0o755,
			}),
		)
		if got.Path != userBin || got.Source != CLISourceUserBin {
			t.Fatalf("got %+v, want user_bin %q", got, userBin)
		}
	})

	t.Run("skips disallowed shell binary on PATH", func(t *testing.T) {
		idePath := "/opt/arduino-ide/resources/app/lib/backend/resources/arduino-cli"
		got := discoverCLI(
			"",
			"linux",
			makeGetenv(map[string]string{"HOME": "/home/dev"}),
			func(string) (string, error) { return "/bin/sh", nil },
			makeStatFn(map[string]fs.FileMode{
				"/bin/sh": 0o755,
				idePath:   0o755,
			}),
		)
		if got.Path != idePath || got.Source != CLISourceArduinoIDE {
			t.Fatalf("got %+v, want IDE %q", got, idePath)
		}
	})

	if runtime.GOOS == "windows" {
		t.Run("skips Windows .bat shim on PATH", func(t *testing.T) {
			idePath := `C:\Users\dev\AppData\Local\Programs\Arduino IDE\resources\app\lib\backend\resources\arduino-cli.exe`
			got := discoverCLI(
				"",
				"windows",
				makeGetenv(map[string]string{"LOCALAPPDATA": `C:\Users\dev\AppData\Local`}),
				func(string) (string, error) { return `C:\tools\arduino-cli.bat`, nil },
				makeStatFn(map[string]fs.FileMode{
					`C:\tools\arduino-cli.bat`: 0o644,
					idePath:                    0o644,
				}),
			)
			if got.Path != idePath || got.Source != CLISourceArduinoIDE {
				t.Fatalf("got %+v, want IDE %q", got, idePath)
			}
		})
	}
}

func TestDiscoverCLI_OSLocationsAndEmptyEnvGuards(t *testing.T) {
	noPath := func(string) (string, error) { return "", errors.New("not found") }

	cases := []struct {
		name       string
		goos       string
		env        map[string]string
		files      map[string]fs.FileMode
		wantPath   string
		wantSource CLIDiscoverySource
	}{
		{
			name: "windows LOCALAPPDATA IDE",
			goos: "windows",
			env:  map[string]string{"LOCALAPPDATA": `C:\Users\dev\AppData\Local`},
			files: map[string]fs.FileMode{
				`C:\Users\dev\AppData\Local\Programs\Arduino IDE\resources\app\lib\backend\resources\arduino-cli.exe`: 0o644,
			},
			wantPath:   `C:\Users\dev\AppData\Local\Programs\Arduino IDE\resources\app\lib\backend\resources\arduino-cli.exe`,
			wantSource: CLISourceArduinoIDE,
		},
		{
			name: "windows ProgramFiles IDE",
			goos: "windows",
			env:  map[string]string{"ProgramFiles": `C:\Program Files`},
			files: map[string]fs.FileMode{
				`C:\Program Files\Arduino IDE\resources\app\lib\backend\resources\arduino-cli.exe`: 0o644,
			},
			wantPath:   `C:\Program Files\Arduino IDE\resources\app\lib\backend\resources\arduino-cli.exe`,
			wantSource: CLISourceArduinoIDE,
		},
		{
			name: "windows ProgramFiles(x86) IDE",
			goos: "windows",
			env:  map[string]string{"ProgramFiles(x86)": `C:\Program Files (x86)`},
			files: map[string]fs.FileMode{
				`C:\Program Files (x86)\Arduino IDE\resources\app\lib\backend\resources\arduino-cli.exe`: 0o644,
			},
			wantPath:   `C:\Program Files (x86)\Arduino IDE\resources\app\lib\backend\resources\arduino-cli.exe`,
			wantSource: CLISourceArduinoIDE,
		},
		{
			name: "windows USERPROFILE go bin",
			goos: "windows",
			env:  map[string]string{"USERPROFILE": `C:\Users\dev`},
			files: map[string]fs.FileMode{
				`C:\Users\dev\go\bin\arduino-cli.exe`: 0o644,
			},
			wantPath:   `C:\Users\dev\go\bin\arduino-cli.exe`,
			wantSource: CLISourceUserBin,
		},
		{
			name: "windows LOCALAPPDATA Arduino15",
			goos: "windows",
			env:  map[string]string{"LOCALAPPDATA": `C:\Users\dev\AppData\Local`},
			files: map[string]fs.FileMode{
				`C:\Users\dev\AppData\Local\Arduino15\arduino-cli.exe`: 0o644,
			},
			wantPath:   `C:\Users\dev\AppData\Local\Arduino15\arduino-cli.exe`,
			wantSource: CLISourceUserBin,
		},
		{
			name: "windows empty env vars do not produce relative paths",
			goos: "windows",
			env:  map[string]string{},
			files: map[string]fs.FileMode{
				`Programs\Arduino IDE\resources\app\lib\backend\resources\arduino-cli.exe`: 0o644,
				`go\bin\arduino-cli.exe`: 0o644,
			},
			wantPath:   "arduino-cli",
			wantSource: CLISourceDefault,
		},
		{
			name: "darwin Applications IDE",
			goos: "darwin",
			env:  map[string]string{"HOME": "/Users/dev"},
			files: map[string]fs.FileMode{
				"/Applications/Arduino IDE.app/Contents/Resources/app/lib/backend/resources/arduino-cli": 0o755,
			},
			wantPath:   "/Applications/Arduino IDE.app/Contents/Resources/app/lib/backend/resources/arduino-cli",
			wantSource: CLISourceArduinoIDE,
		},
		{
			name: "darwin user Applications IDE",
			goos: "darwin",
			env:  map[string]string{"HOME": "/Users/dev"},
			files: map[string]fs.FileMode{
				"/Users/dev/Applications/Arduino IDE.app/Contents/Resources/app/lib/backend/resources/arduino-cli": 0o755,
			},
			wantPath:   "/Users/dev/Applications/Arduino IDE.app/Contents/Resources/app/lib/backend/resources/arduino-cli",
			wantSource: CLISourceArduinoIDE,
		},
		{
			name: "darwin homebrew user_bin",
			goos: "darwin",
			env:  map[string]string{"HOME": "/Users/dev"},
			files: map[string]fs.FileMode{
				"/opt/homebrew/bin/arduino-cli": 0o755,
			},
			wantPath:   "/opt/homebrew/bin/arduino-cli",
			wantSource: CLISourceUserBin,
		},
		{
			name: "darwin local bin",
			goos: "darwin",
			env:  map[string]string{"HOME": "/Users/dev"},
			files: map[string]fs.FileMode{
				"/Users/dev/.local/bin/arduino-cli": 0o755,
			},
			wantPath:   "/Users/dev/.local/bin/arduino-cli",
			wantSource: CLISourceUserBin,
		},
		{
			name: "linux /usr/lib IDE",
			goos: "linux",
			env:  map[string]string{"HOME": "/home/dev"},
			files: map[string]fs.FileMode{
				"/usr/lib/arduino-ide/resources/app/lib/backend/resources/arduino-cli": 0o755,
			},
			wantPath:   "/usr/lib/arduino-ide/resources/app/lib/backend/resources/arduino-cli",
			wantSource: CLISourceArduinoIDE,
		},
		{
			name: "linux user Applications IDE",
			goos: "linux",
			env:  map[string]string{"HOME": "/home/dev"},
			files: map[string]fs.FileMode{
				"/home/dev/Applications/arduino-ide/resources/app/lib/backend/resources/arduino-cli": 0o755,
			},
			wantPath:   "/home/dev/Applications/arduino-ide/resources/app/lib/backend/resources/arduino-cli",
			wantSource: CLISourceArduinoIDE,
		},
		{
			name: "linux empty HOME skips tilde paths",
			goos: "linux",
			env:  map[string]string{},
			files: map[string]fs.FileMode{
				"/.local/bin/arduino-cli": 0o755,
				".local/bin/arduino-cli":  0o755,
				"go/bin/arduino-cli":      0o755,
				"Applications/arduino-ide/resources/app/lib/backend/resources/arduino-cli": 0o755,
			},
			wantPath:   "arduino-cli",
			wantSource: CLISourceDefault,
		},
		{
			name:       "fallback default when nothing found",
			goos:       "linux",
			env:        map[string]string{"HOME": "/home/dev"},
			files:      map[string]fs.FileMode{},
			wantPath:   "arduino-cli",
			wantSource: CLISourceDefault,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := discoverCLI("", tc.goos, makeGetenv(tc.env), noPath, makeStatFn(tc.files))
			if got.Path != tc.wantPath || got.Source != tc.wantSource {
				t.Fatalf("got %+v, want {Path:%q Source:%q}", got, tc.wantPath, tc.wantSource)
			}
		})
	}
}
