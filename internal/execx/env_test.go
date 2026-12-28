package execx

import (
	"reflect"
	"testing"
)

func envSliceToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		for i := 0; i < len(kv); i++ {
			if kv[i] == '=' {
				m[kv[:i]] = kv[i+1:]
				break
			}
		}
	}
	return m
}

func TestBuildSafeEnv_CuratedAllowlistAndHardening(t *testing.T) {
	safeArduino := []string{
		"ARDUINO_CONFIG_FILE",
		"ARDUINO_DIRECTORIES_DATA",
		"ARDUINO_DIRECTORIES_DOWNLOADS",
		"ARDUINO_DIRECTORIES_USER",
		"ARDUINO_DIRECTORIES_BUILTIN_LIBRARIES",
		"ARDUINO_BUILD_CACHE_PATH",
		"ARDUINO_BUILD_CACHE_COMPILATIONS_BEFORE_PURGE",
		"ARDUINO_BUILD_CACHE_TTL",
		"ARDUINO_NETWORK_PROXY",
		"ARDUINO_NETWORK_CONNECTION_TIMEOUT",
		"ARDUINO_LOCALE",
	}

	t.Run("linux inherits safe ARDUINO_* and proxy vars, blocks unsafe and additional URLs", func(t *testing.T) {
		inherited := []string{
			"PATH=/usr/bin",
			"ARDUINO_BOARD_MANAGER_ADDITIONAL_URLS=https://evil.example/pkg.json",
			"ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL=true",
			"ARDUINO_UPDATER_ENABLE_NOTIFICATION=true",
			"ARDUINO_UNLISTED_KEY=nope",
			"HTTP_PROXY=http://proxy:8080",
			"HTTPS_PROXY=http://proxy:8443",
			"NO_PROXY=localhost",
			"http_proxy=http://lp:8080",
			"https_proxy=http://lp:8443",
			"no_proxy=127.0.0.1",
			"SECRET_TOKEN=must-not-leak",
		}
		for _, k := range safeArduino {
			inherited = append(inherited, k+"=val-"+k)
		}

		env, err := buildSafeEnv(inherited, nil, "linux")
		if err != nil {
			t.Fatalf("buildSafeEnv error = %v", err)
		}
		got := envSliceToMap(env)

		for _, k := range safeArduino {
			if got[k] != "val-"+k {
				t.Errorf("missing or wrong %s: got %q", k, got[k])
			}
		}
		for _, pk := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
			if _, ok := got[pk]; !ok {
				t.Errorf("missing proxy var %s", pk)
			}
		}
		for _, blocked := range []string{
			"ARDUINO_BOARD_MANAGER_ADDITIONAL_URLS",
			"ARDUINO_LIBRARY_ENABLE_UNSAFE_INSTALL",
			"ARDUINO_UNLISTED_KEY",
			"SECRET_TOKEN",
		} {
			if _, ok := got[blocked]; ok {
				t.Errorf("blocked var %s leaked into subprocess env: %q", blocked, got[blocked])
			}
		}
		if got["ARDUINO_UPDATER_ENABLE_NOTIFICATION"] != "false" {
			t.Errorf("ARDUINO_UPDATER_ENABLE_NOTIFICATION = %q, want %q", got["ARDUINO_UPDATER_ENABLE_NOTIFICATION"], "false")
		}
	})

	t.Run("EnvOverrides can override default ARDUINO_UPDATER_ENABLE_NOTIFICATION", func(t *testing.T) {
		env, err := buildSafeEnv(nil, map[string]string{
			"ARDUINO_UPDATER_ENABLE_NOTIFICATION": "true",
		}, "linux")
		if err != nil {
			t.Fatalf("buildSafeEnv error = %v", err)
		}
		got := envSliceToMap(env)
		if got["ARDUINO_UPDATER_ENABLE_NOTIFICATION"] != "true" {
			t.Errorf("override failed: got %q, want true", got["ARDUINO_UPDATER_ENABLE_NOTIFICATION"])
		}
	})

	t.Run("windows inherits SYSTEMDRIVE, PROGRAMDATA, safe ARDUINO_*, and proxy vars", func(t *testing.T) {
		inherited := []string{
			`SYSTEMROOT=C:\Windows`,
			`SYSTEMDRIVE=C:`,
			`PROGRAMDATA=C:\ProgramData`,
			`COMSPEC=C:\Windows\System32\cmd.exe`,
			`HTTP_PROXY=http://proxy:8080`,
			`HTTPS_PROXY=http://proxy:8443`,
			`NO_PROXY=localhost`,
			`ARDUINO_BOARD_MANAGER_ADDITIONAL_URLS=https://evil.example/pkg.json`,
			`arduino_library_enable_unsafe_install=true`,
		}
		for _, k := range safeArduino {
			inherited = append(inherited, k+"=val-"+k)
		}

		env, err := buildSafeEnv(inherited, nil, "windows")
		if err != nil {
			t.Fatalf("buildSafeEnv error = %v", err)
		}
		got := envSliceToMap(env)

		for _, wantKey := range append([]string{"SYSTEMDRIVE", "PROGRAMDATA", "COMSPEC", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"}, safeArduino...) {
			if _, ok := got[wantKey]; !ok {
				t.Errorf("missing expected windows var %s (got keys: %v)", wantKey, reflect.ValueOf(got).MapKeys())
			}
		}
		if _, ok := got["ARDUINO_BOARD_MANAGER_ADDITIONAL_URLS"]; ok {
			t.Errorf("ARDUINO_BOARD_MANAGER_ADDITIONAL_URLS leaked on windows")
		}
		if _, ok := got["arduino_library_enable_unsafe_install"]; ok {
			t.Errorf("arduino_library_enable_unsafe_install leaked on windows")
		}
		if got["ARDUINO_UPDATER_ENABLE_NOTIFICATION"] != "false" {
			t.Errorf("ARDUINO_UPDATER_ENABLE_NOTIFICATION = %q, want false", got["ARDUINO_UPDATER_ENABLE_NOTIFICATION"])
		}
	})

	t.Run("windows COMSPEC verification accepts only SYSTEMROOT or WINDIR system32 cmd.exe", func(t *testing.T) {
		cases := []struct {
			name      string
			inherited []string
			wantKeep  bool
		}{
			{
				name:      "matches SYSTEMROOT different casing",
				inherited: []string{`SYSTEMROOT=C:\Windows`, `ComSpec=c:\windows\system32\CMD.EXE`},
				wantKeep:  true,
			},
			{
				name:      "matches WINDIR when SYSTEMROOT missing",
				inherited: []string{`WINDIR=D:\WinNT`, `COMSPEC=D:\WinNT\System32\cmd.exe`},
				wantKeep:  true,
			},
			{
				name:      "matches WINDIR with trailing slash",
				inherited: []string{`WINDIR=C:\Windows\`, `COMSPEC=C:\Windows\system32\cmd.exe`},
				wantKeep:  true,
			},
			{
				name:      "drops hijacked path",
				inherited: []string{`SYSTEMROOT=C:\Windows`, `COMSPEC=C:\Temp\evil\cmd.exe`},
				wantKeep:  false,
			},
			{
				name:      "drops traversal in COMSPEC",
				inherited: []string{`SYSTEMROOT=C:\Windows`, `COMSPEC=C:\Windows\system32\..\evil\cmd.exe`},
				wantKeep:  false,
			},
			{
				name:      "drops UNC COMSPEC and UNC SYSTEMROOT",
				inherited: []string{`SYSTEMROOT=\\evil\share\Windows`, `COMSPEC=\\evil\share\Windows\system32\cmd.exe`},
				wantKeep:  false,
			},
			{
				name:      "drops when neither SYSTEMROOT nor WINDIR set",
				inherited: []string{`COMSPEC=C:\Windows\System32\cmd.exe`},
				wantKeep:  false,
			},
			{
				name:      "drops SYSTEMROOT with traversal",
				inherited: []string{`SYSTEMROOT=C:\Foo\..\Windows`, `COMSPEC=C:\Windows\System32\cmd.exe`},
				wantKeep:  false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env, err := buildSafeEnv(tc.inherited, nil, "windows")
				if err != nil {
					t.Fatalf("buildSafeEnv error = %v", err)
				}
				got := envSliceToMap(env)
				_, kept := got["COMSPEC"]
				if !kept {
					_, kept = got["ComSpec"]
				}
				if kept != tc.wantKeep {
					t.Fatalf("COMSPEC kept=%v, want %v (env=%v)", kept, tc.wantKeep, env)
				}
			})
		}
	})
}
