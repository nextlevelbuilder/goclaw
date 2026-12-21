package cmd

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/config"
)

func newTestDoctorEnv(goos string, envMap map[string]string) *doctorEnv {
	return &doctorEnv{
		goos: goos,
		homeDir: func() (string, error) {
			return "/nonexistent-test-home", nil
		},
		getenv: func(k string) string {
			if envMap == nil {
				return ""
			}
			return envMap[k]
		},
		stat:         os.Stat,
		readFile:     os.ReadFile,
		readDir:      os.ReadDir,
		evalSymlinks: filepath.EvalSymlinks,
		isExecutable: func(_ string, info os.FileInfo, _ string) bool {
			if info == nil || info.IsDir() {
				return false
			}
			return info.Mode().Perm()&0o111 != 0
		},
		executable: func() (string, error) {
			return "/tmp/go-build12345/exe/doctor.test", nil
		},
		inContainer:    func() bool { return false },
		isAlpine:       func() bool { return false },
		hasEmbeddedUI:  func() bool { return true },
		embeddedAssets: func() fs.FS { return fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<!doctype html>")}} },
		launchdDirs:    []string{},
		systemdDirs:    []string{},
		httpClient: &http.Client{
			Timeout: 2 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func writeDoctorTestExecutable(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

// ---------------------------------------------------------------------------
// Check A & Parser Tests: LaunchAgent plist & systemd units
// ---------------------------------------------------------------------------

func TestParseLaunchdPlistAllowlistsEnvAndHandlesEdgeCases(t *testing.T) {
	raw := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<!-- leading comment -->
<dict>
	<key>Label</key>
	<!-- inline comment -->
	<string>local.goclaw</string>
	<key>Program</key>
	<string>/Users/mini/goclaw/goclaw</string>
	<key>ProgramArguments</key>
	<array>
		<string>/Users/mini/goclaw/goclaw</string>
		<string>--config</string>
		<string>/Users/mini/goclaw/config.json</string>
	</array>
	<key>WorkingDirectory</key>
	<string>/Users/mini/goclaw</string>
	<key>KeepAlive</key>
	<dict/>
	<key>Disabled</key>
	<false/>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>EmptyArray</key>
	<array/>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>/opt/homebrew/bin:/usr/bin:/bin</string>
		<key>GOCLAW_DATA_DIR</key>
		<string>/Users/mini/.goclaw/data</string>
		<key>GOCLAW_GATEWAY_TOKEN</key>
		<string>super-secret-token</string>
		<key>GOCLAW_POSTGRES_DSN</key>
		<string>postgres://user:secret@localhost:5432/db</string>
		<key>GOCLAW_ENCRYPTION_KEY</key>
		<string>top-secret-key</string>
		<key>ANTHROPIC_API_KEY</key>
		<string>sk-ant-secret</string>
	</dict>
</dict>
</plist>`)

	svc, err := parseLaunchdPlist(raw)
	if err != nil {
		t.Fatalf("parseLaunchdPlist() error = %v", err)
	}
	if svc.Label != "local.goclaw" {
		t.Errorf("Label = %q, want local.goclaw", svc.Label)
	}
	if svc.Program != "/Users/mini/goclaw/goclaw" {
		t.Errorf("Program = %q, want /Users/mini/goclaw/goclaw", svc.Program)
	}
	if len(svc.ProgramArguments) != 3 {
		t.Errorf("ProgramArguments = %v, want 3 items", svc.ProgramArguments)
	}
	if svc.WorkingDirectory != "/Users/mini/goclaw" {
		t.Errorf("WorkingDirectory = %q, want /Users/mini/goclaw", svc.WorkingDirectory)
	}
	if svc.Disabled {
		t.Errorf("Disabled = true, want false")
	}
	if !svc.HasExplicitPATH || svc.Env["PATH"] != "/opt/homebrew/bin:/usr/bin:/bin" {
		t.Errorf("PATH = %q (explicit=%v), want /opt/homebrew/bin:/usr/bin:/bin", svc.Env["PATH"], svc.HasExplicitPATH)
	}
	if svc.Env["GOCLAW_DATA_DIR"] != "/Users/mini/.goclaw/data" {
		t.Errorf("GOCLAW_DATA_DIR = %q", svc.Env["GOCLAW_DATA_DIR"])
	}
	for _, secretKey := range []string{"GOCLAW_GATEWAY_TOKEN", "GOCLAW_POSTGRES_DSN", "GOCLAW_ENCRYPTION_KEY", "ANTHROPIC_API_KEY"} {
		if _, exists := svc.Env[secretKey]; exists {
			t.Fatalf("secret env key %q must NOT be extracted into managedServiceSpec.Env", secretKey)
		}
	}
}

func TestTokenizeSystemdLineAndParseSystemdUnit(t *testing.T) {
	unit := `
[Unit]
Description=GoClaw Gateway

[Service]
WorkingDirectory=/opt/goclaw/current
Environment="PATH=/usr/local/bin:/usr/bin:/bin" "GOCLAW_DATA_DIR=/var/lib/goclaw/data" \
  "GOCLAW_GATEWAY_TOKEN=must-not-extract"
EnvironmentFile=/etc/goclaw/goclaw.env
EnvironmentFile=-/etc/goclaw/optional-missing.env
ExecStart=
ExecStart=-@/opt/goclaw/current/goclaw \
  --config "/etc/goclaw/config.json"
`
	envFile := `
# comment
export GOCLAW_WORKSPACE="/var/lib/goclaw/workspace"
GOCLAW_POSTGRES_DSN=postgres://secret:pass@localhost/db
RUNTIME_DIR=/var/lib/goclaw/data/.runtime
`
	readFile := func(p string) ([]byte, error) {
		switch p {
		case "/etc/goclaw/goclaw.env":
			return []byte(envFile), nil
		default:
			return nil, os.ErrNotExist
		}
	}

	svc := managedServiceSpec{Kind: serviceKindSystemd, Name: "goclaw.service", Env: map[string]string{}}
	parseSystemdUnit([]byte(unit), &svc, readFile)

	if svc.Program != "/opt/goclaw/current/goclaw" {
		t.Errorf("Program = %q, want /opt/goclaw/current/goclaw", svc.Program)
	}
	if len(svc.ProgramArguments) != 3 || svc.ProgramArguments[2] != "/etc/goclaw/config.json" {
		t.Errorf("ProgramArguments = %v", svc.ProgramArguments)
	}
	if svc.WorkingDirectory != "/opt/goclaw/current" {
		t.Errorf("WorkingDirectory = %q", svc.WorkingDirectory)
	}
	if !svc.HasExplicitPATH || svc.Env["PATH"] != "/usr/local/bin:/usr/bin:/bin" {
		t.Errorf("PATH = %q (explicit=%v)", svc.Env["PATH"], svc.HasExplicitPATH)
	}
	if svc.Env["GOCLAW_WORKSPACE"] != "/var/lib/goclaw/workspace" {
		t.Errorf("GOCLAW_WORKSPACE = %q", svc.Env["GOCLAW_WORKSPACE"])
	}
	if svc.Env["RUNTIME_DIR"] != "/var/lib/goclaw/data/.runtime" {
		t.Errorf("RUNTIME_DIR = %q", svc.Env["RUNTIME_DIR"])
	}
	if _, leaked := svc.Env["GOCLAW_GATEWAY_TOKEN"]; leaked {
		t.Fatal("GOCLAW_GATEWAY_TOKEN leaked from systemd Environment=")
	}
	if _, leaked := svc.Env["GOCLAW_POSTGRES_DSN"]; leaked {
		t.Fatal("GOCLAW_POSTGRES_DSN leaked from systemd EnvironmentFile=")
	}
	if len(svc.EnvFileNotices) != 0 {
		t.Errorf("unexpected EnvFileNotices = %v", svc.EnvFileNotices)
	}

	// Verify Windows backslashes inside unquoted paths are not stripped.
	tokens := tokenizeSystemdLine(`C:\Users\mini\goclaw\goclaw.exe --config "C:\Users\mini\config.json"`)
	if len(tokens) != 3 || tokens[0] != `C:\Users\mini\goclaw\goclaw.exe` || tokens[2] != `C:\Users\mini\config.json` {
		t.Errorf("tokenizeSystemdLine mangled Windows paths: %v", tokens)
	}
}

func TestParseSystemdUnitPermissionDeniedEnvFileIsNonFatal(t *testing.T) {
	unit := `
[Service]
ExecStart=/usr/local/bin/goclaw
EnvironmentFile=/etc/goclaw/goclaw.env
`
	readFile := func(string) ([]byte, error) {
		return nil, os.ErrPermission
	}
	svc := managedServiceSpec{Kind: serviceKindSystemd, Name: "goclaw.service", Env: map[string]string{}}
	parseSystemdUnit([]byte(unit), &svc, readFile)

	if svc.ParseErr != nil {
		t.Fatalf("unexpected ParseErr: %v", svc.ParseErr)
	}
	if len(svc.EnvFileNotices) != 1 || !strings.Contains(svc.EnvFileNotices[0], "permission denied") {
		t.Errorf("EnvFileNotices = %v, want permission denied notice", svc.EnvFileNotices)
	}
}

func TestCheckManagedServiceEntrypointDarwinScenarios(t *testing.T) {
	t.Run("no LaunchAgent found passes cleanly", func(t *testing.T) {
		dir := t.TempDir()
		env := newTestDoctorEnv("darwin", nil)
		env.launchdDirs = []string{dir}

		res, svcs := checkManagedServiceEntrypoint(env)
		if res.Status != doctorPass {
			t.Fatalf("Status = %s, want PASS (%s / %v)", res.Status, res.Summary, res.Details)
		}
		if len(svcs) != 0 {
			t.Fatalf("services = %d, want 0", len(svcs))
		}
	})

	t.Run("missing retired start-goclaw.sh fails with contract hint", func(t *testing.T) {
		launchDir := t.TempDir()
		missingScript := filepath.Join(t.TempDir(), "start-goclaw.sh")
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>local.goclaw</string>
  <key>Program</key><string>` + missingScript + `</string>
</dict></plist>`
		if err := os.WriteFile(filepath.Join(launchDir, "local.goclaw.plist"), []byte(plist), 0o644); err != nil {
			t.Fatal(err)
		}

		env := newTestDoctorEnv("darwin", nil)
		env.launchdDirs = []string{launchDir}

		res, svcs := checkManagedServiceEntrypoint(env)
		if res.Status != doctorFail {
			t.Fatalf("Status = %s, want FAIL (%s)", res.Status, res.Summary)
		}
		if len(svcs) != 1 {
			t.Fatalf("services = %d, want 1", len(svcs))
		}
		joined := strings.Join(res.Details, "\n")
		if !strings.Contains(joined, "does not exist") || !strings.Contains(joined, "retired startup script") {
			t.Errorf("details missing expected diagnosis: %s", joined)
		}
	})

	t.Run("existing retired start-goclaw.sh warns", func(t *testing.T) {
		launchDir := t.TempDir()
		workDir := t.TempDir()
		script := writeDoctorTestExecutable(t, workDir, "start-goclaw.sh", "#!/bin/sh\n")
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>local.goclaw</string>
  <key>Program</key><string>` + script + `</string>
  <key>WorkingDirectory</key><string>` + workDir + `</string>
</dict></plist>`
		if err := os.WriteFile(filepath.Join(launchDir, "local.goclaw.plist"), []byte(plist), 0o644); err != nil {
			t.Fatal(err)
		}

		env := newTestDoctorEnv("darwin", nil)
		env.launchdDirs = []string{launchDir}

		res, _ := checkManagedServiceEntrypoint(env)
		if res.Status != doctorWarn {
			t.Fatalf("Status = %s, want WARN (%s / %v)", res.Status, res.Summary, res.Details)
		}
		if !strings.Contains(strings.Join(res.Details, "\n"), "retired startup script") {
			t.Errorf("details = %v", res.Details)
		}
	})

	t.Run("shell wrapper referencing retired script warns across flag forms", func(t *testing.T) {
		binDir := t.TempDir()
		bashBin := writeDoctorTestExecutable(t, binDir, "bash", "#!/bin/sh\n")
		envBin := writeDoctorTestExecutable(t, binDir, "env", "#!/bin/sh\n")

		cases := []struct {
			name string
			args []string
		}{
			{"sh -c", []string{bashBin, "-c", "source .env.local && ./start-goclaw.sh"}},
			{"bash -l -c", []string{bashBin, "-l", "-c", "exec /Users/mini/goclaw/start-goclaw.sh"}},
			{"env bash -lc", []string{envBin, "bash", "-lc", "./start-goclaw.sh"}},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				launchDir := t.TempDir()
				var argXML strings.Builder
				for _, a := range tc.args {
					argXML.WriteString("<string>" + a + "</string>")
				}
				plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>local.goclaw</string>
  <key>ProgramArguments</key><array>` + argXML.String() + `</array>
</dict></plist>`
				if err := os.WriteFile(filepath.Join(launchDir, "local.goclaw.plist"), []byte(plist), 0o644); err != nil {
					t.Fatal(err)
				}
				env := newTestDoctorEnv("darwin", nil)
				env.launchdDirs = []string{launchDir}

				res, _ := checkManagedServiceEntrypoint(env)
				if res.Status != doctorWarn {
					t.Fatalf("Status = %s, want WARN (%s / %v)", res.Status, res.Summary, res.Details)
				}
			})
		}
	})

	t.Run("valid goclaw binary passes and detects binary drift when CLI differs", func(t *testing.T) {
		launchDir := t.TempDir()
		workDir := t.TempDir()
		svcBin := writeDoctorTestExecutable(t, workDir, "goclaw", "#!/bin/sh\n")
		otherDir := t.TempDir()
		otherBin := writeDoctorTestExecutable(t, otherDir, "goclaw", "#!/bin/sh\n")

		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>local.goclaw</string>
  <key>ProgramArguments</key><array><string>` + svcBin + `</string></array>
  <key>WorkingDirectory</key><string>` + workDir + `</string>
</dict></plist>`
		if err := os.WriteFile(filepath.Join(launchDir, "local.goclaw.plist"), []byte(plist), 0o644); err != nil {
			t.Fatal(err)
		}

		// Same binary -> PASS
		env := newTestDoctorEnv("darwin", nil)
		env.launchdDirs = []string{launchDir}
		env.executable = func() (string, error) { return svcBin, nil }
		res, _ := checkManagedServiceEntrypoint(env)
		if res.Status != doctorPass {
			t.Fatalf("same binary: Status = %s, want PASS (%v)", res.Status, res.Details)
		}

		// Different installed binary -> WARN
		env.executable = func() (string, error) { return otherBin, nil }
		res, _ = checkManagedServiceEntrypoint(env)
		if res.Status != doctorWarn {
			t.Fatalf("different binary: Status = %s, want WARN (%v)", res.Status, res.Details)
		}
		if !strings.Contains(strings.Join(res.Details, "\n"), "differs from current CLI binary") {
			t.Errorf("details = %v", res.Details)
		}
	})

	t.Run("missing WorkingDirectory fails", func(t *testing.T) {
		launchDir := t.TempDir()
		binDir := t.TempDir()
		svcBin := writeDoctorTestExecutable(t, binDir, "goclaw", "#!/bin/sh\n")
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>local.goclaw</string>
  <key>Program</key><string>` + svcBin + `</string>
  <key>WorkingDirectory</key><string>` + filepath.Join(t.TempDir(), "does-not-exist") + `</string>
</dict></plist>`
		if err := os.WriteFile(filepath.Join(launchDir, "local.goclaw.plist"), []byte(plist), 0o644); err != nil {
			t.Fatal(err)
		}
		env := newTestDoctorEnv("darwin", nil)
		env.launchdDirs = []string{launchDir}

		res, _ := checkManagedServiceEntrypoint(env)
		if res.Status != doctorFail {
			t.Fatalf("Status = %s, want FAIL (%v)", res.Status, res.Details)
		}
	})

	t.Run("disabled LaunchAgent does not fail on stale path", func(t *testing.T) {
		launchDir := t.TempDir()
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>local.goclaw</string>
  <key>Program</key><string>/nonexistent/start-goclaw.sh</string>
  <key>Disabled</key><true/>
</dict></plist>`
		if err := os.WriteFile(filepath.Join(launchDir, "local.goclaw.plist"), []byte(plist), 0o644); err != nil {
			t.Fatal(err)
		}
		env := newTestDoctorEnv("darwin", nil)
		env.launchdDirs = []string{launchDir}

		res, _ := checkManagedServiceEntrypoint(env)
		if res.Status != doctorPass {
			t.Fatalf("Status = %s, want PASS for disabled plist (%v)", res.Status, res.Details)
		}
	})

	t.Run("binary plist conversion hook works and errors cleanly", func(t *testing.T) {
		launchDir := t.TempDir()
		binDir := t.TempDir()
		svcBin := writeDoctorTestExecutable(t, binDir, "goclaw", "#!/bin/sh\n")
		plistPath := filepath.Join(launchDir, "local.goclaw.plist")
		if err := os.WriteFile(plistPath, []byte("bplist00binary-bytes"), 0o644); err != nil {
			t.Fatal(err)
		}

		env := newTestDoctorEnv("darwin", nil)
		env.launchdDirs = []string{launchDir}
		env.convertBinaryPlist = func(string) ([]byte, error) {
			return []byte(`<plist version="1.0"><dict><key>Program</key><string>` + svcBin + `</string></dict></plist>`), nil
		}
		res, _ := checkManagedServiceEntrypoint(env)
		if res.Status != doctorPass {
			t.Fatalf("converted bplist Status = %s, want PASS (%v)", res.Status, res.Details)
		}

		env.convertBinaryPlist = func(string) ([]byte, error) { return nil, errors.New("plutil unavailable") }
		res, _ = checkManagedServiceEntrypoint(env)
		if res.Status != doctorWarn {
			t.Fatalf("failed bplist conversion Status = %s, want WARN (%v)", res.Status, res.Details)
		}
	})
}

func TestCheckManagedServiceEntrypointLinuxSystemd(t *testing.T) {
	unitDir := t.TempDir()
	binDir := t.TempDir()
	svcBin := writeDoctorTestExecutable(t, binDir, "goclaw", "#!/bin/sh\n")

	// Backup unit should be ignored so it never causes false failures.
	if err := os.WriteFile(filepath.Join(unitDir, "goclaw-backup-r2.service"), []byte("[Service]\nExecStart=/nonexistent/backup\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "goclaw.service"), []byte("[Service]\nExecStart="+svcBin+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	env := newTestDoctorEnv("linux", nil)
	env.systemdDirs = []string{unitDir}

	res, svcs := checkManagedServiceEntrypoint(env)
	if res.Status != doctorPass {
		t.Fatalf("Status = %s, want PASS (%v)", res.Status, res.Details)
	}
	if len(svcs) != 1 || svcs[0].Name != "goclaw.service" {
		t.Fatalf("services = %+v, want only goclaw.service", svcs)
	}
}

// ---------------------------------------------------------------------------
// Check B Tests: Binary / Web UI Build Contract
// ---------------------------------------------------------------------------

func TestCheckBinaryUIContract(t *testing.T) {
	t.Run("backend-only build without live gateway warns", func(t *testing.T) {
		env := newTestDoctorEnv("darwin", nil)
		env.hasEmbeddedUI = func() bool { return false }
		env.embeddedAssets = func() fs.FS { return nil }
		env.httpClient = nil // skip network

		res := checkBinaryUIContract(env, config.Default())
		if res.Status != doctorWarn {
			t.Fatalf("Status = %s, want WARN", res.Status)
		}
		if !strings.Contains(res.Summary, "backend-only") {
			t.Errorf("Summary = %q", res.Summary)
		}
	})

	t.Run("embedui build with nil assets or missing index.html fails", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			fsys fs.FS
		}{
			{"nil fs", nil},
			{"empty fs", fstest.MapFS{}},
			{"empty index.html", fstest.MapFS{"index.html": &fstest.MapFile{Data: nil}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := newTestDoctorEnv("darwin", nil)
				env.hasEmbeddedUI = func() bool { return true }
				env.embeddedAssets = func() fs.FS { return tc.fsys }
				env.httpClient = nil

				res := checkBinaryUIContract(env, config.Default())
				if res.Status != doctorFail {
					t.Fatalf("Status = %s, want FAIL (%s)", res.Status, res.Summary)
				}
			})
		}
	})

	t.Run("embedui build with live gateway serving HTML passes", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/health":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"ok","protocol":3}`))
			case "/":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<!doctype html><html></html>`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		env := newTestDoctorEnv("darwin", nil)
		env.gatewayBaseURL = srv.URL
		env.httpClient = srv.Client()

		res := checkBinaryUIContract(env, config.Default())
		if res.Status != doctorPass {
			t.Fatalf("Status = %s, want PASS (%s / %v)", res.Status, res.Summary, res.Details)
		}
		if !strings.Contains(strings.Join(res.Details, "\n"), "serving Web UI") {
			t.Errorf("Details = %v", res.Details)
		}
	})

	t.Run("embedui binary with live backend-only GoClaw gateway escalates to FAIL", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			rootStatus int
			rootCT     string
			rootBody   string
		}{
			{"JSON handleIndex", http.StatusOK, "application/json", `{"service":"goclaw","status":"ok","protocol":3}`},
			{"404 legacy backend-only", http.StatusNotFound, "text/plain", "404 page not found"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/health" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"status":"ok","protocol":3}`))
						return
					}
					w.Header().Set("Content-Type", tc.rootCT)
					w.WriteHeader(tc.rootStatus)
					_, _ = w.Write([]byte(tc.rootBody))
				}))
				defer srv.Close()

				env := newTestDoctorEnv("darwin", nil)
				env.gatewayBaseURL = srv.URL
				env.httpClient = srv.Client()

				res := checkBinaryUIContract(env, config.Default())
				if res.Status != doctorFail {
					t.Fatalf("Status = %s, want FAIL (%s / %v)", res.Status, res.Summary, res.Details)
				}
			})
		}
	})

	t.Run("non-GoClaw listener on same port does not cause false FAIL", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("unrelated service"))
		}))
		defer srv.Close()

		env := newTestDoctorEnv("darwin", nil)
		env.gatewayBaseURL = srv.URL
		env.httpClient = srv.Client()

		res := checkBinaryUIContract(env, config.Default())
		if res.Status != doctorPass {
			t.Fatalf("Status = %s, want PASS when listener is not GoClaw (%s / %v)", res.Status, res.Summary, res.Details)
		}
	})
}

// ---------------------------------------------------------------------------
// Check C Tests: Runtime Path Assumptions
// ---------------------------------------------------------------------------

func TestCheckRuntimePathAssumptions(t *testing.T) {
	t.Run("containerized runtime passes with /app paths", func(t *testing.T) {
		env := newTestDoctorEnv("linux", map[string]string{
			"GOCLAW_DATA_DIR":  "/app/data",
			"GOCLAW_WORKSPACE": "/app/workspace",
			"RUNTIME_DIR":      "/app/data/.runtime",
		})
		env.inContainer = func() bool { return true }

		cfg := config.Default()
		cfg.DataDir = "/app/data"
		cfg.Agents.Defaults.Workspace = "/app/workspace"

		res := checkRuntimePathAssumptions(env, cfg, "/app/config.json", nil)
		if res.Status != doctorPass {
			t.Fatalf("Status = %s, want PASS in container (%v)", res.Status, res.Details)
		}
	})

	t.Run("non-container darwin flags /app env, config, and service plist paths", func(t *testing.T) {
		env := newTestDoctorEnv("darwin", map[string]string{
			"GOCLAW_DATA_DIR": "/app/data",
			"PYTHONPATH":      "/app/data/.runtime/pip:/usr/local/lib/python",
		})
		cfg := config.Default()
		cfg.Agents.Defaults.Workspace = "/app/workspace"

		services := []managedServiceSpec{
			{
				Kind: serviceKindLaunchd,
				Name: "local.goclaw.plist",
				Env: map[string]string{
					"RUNTIME_DIR": "/app/data/.runtime",
				},
			},
		}

		res := checkRuntimePathAssumptions(env, cfg, "/Users/mini/goclaw/config.json", services)
		if res.Status != doctorWarn {
			t.Fatalf("Status = %s, want WARN (%s)", res.Status, res.Summary)
		}
		joined := strings.Join(res.Details, "\n")
		for _, want := range []string{"GOCLAW_DATA_DIR", "PYTHONPATH", "agents.defaults.workspace", "local.goclaw.plist: env RUNTIME_DIR"} {
			if !strings.Contains(joined, want) {
				t.Errorf("details missing %q:\n%s", want, joined)
			}
		}
	})

	t.Run("non-container darwin warns when runtime dir falls back to missing /var/lib/goclaw/data/.runtime", func(t *testing.T) {
		env := newTestDoctorEnv("darwin", map[string]string{})
		env.stat = func(p string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		cfg := config.Default()
		res := checkRuntimePathAssumptions(env, cfg, "/Users/mini/goclaw/config.json", nil)
		if res.Status != doctorWarn {
			t.Fatalf("Status = %s, want WARN (%s / %v)", res.Status, res.Summary, res.Details)
		}
		if !strings.Contains(strings.Join(res.Details, "\n"), "/var/lib/goclaw/data/.runtime") {
			t.Errorf("details = %v", res.Details)
		}
	})

	t.Run("non-container darwin with explicit local data dir passes and does not flag /Applications", func(t *testing.T) {
		env := newTestDoctorEnv("darwin", map[string]string{
			"GOCLAW_DATA_DIR": "/Users/mini/.goclaw/data",
		})
		cfg := config.Default()
		cfg.DataDir = "/Users/mini/.goclaw/data"
		cfg.Agents.Defaults.Workspace = "/Applications/GoClaw/workspace"

		res := checkRuntimePathAssumptions(env, cfg, "/Users/mini/.goclaw/config.json", nil)
		if res.Status != doctorPass {
			t.Fatalf("Status = %s, want PASS (%s / %v)", res.Status, res.Summary, res.Details)
		}
	})

	t.Run("non-container windows catches backslash /app runtime default", func(t *testing.T) {
		env := newTestDoctorEnv("windows", map[string]string{})
		res := checkRuntimePathAssumptions(env, config.Default(), `C:\goclaw\config.json`, nil)
		if res.Status != doctorWarn {
			t.Fatalf("Status = %s, want WARN for Windows /app/data/.runtime fallback (%v)", res.Status, res.Details)
		}
	})

	t.Run("bare-metal linux with /var/lib/goclaw/data/.runtime passes cleanly", func(t *testing.T) {
		env := newTestDoctorEnv("linux", map[string]string{})
		res := checkRuntimePathAssumptions(env, config.Default(), "/etc/goclaw/config.json", nil)
		if res.Status != doctorPass {
			t.Fatalf("Status = %s, want PASS on bare-metal Linux (%v)", res.Status, res.Details)
		}
	})
}

// ---------------------------------------------------------------------------
// Check D Tests: Managed-Runtime Tool Resolution
// ---------------------------------------------------------------------------

func TestCheckManagedRuntimeTools(t *testing.T) {
	t.Run("detects macOS launchd default PATH vs Homebrew shell PATH mismatch", func(t *testing.T) {
		root := t.TempDir()
		brewBin := filepath.Join(root, "homebrew", "bin")
		sysBin := filepath.Join(root, "sys", "bin")

		writeDoctorTestExecutable(t, brewBin, "python3", "#!/bin/sh\n")
		writeDoctorTestExecutable(t, brewBin, "pip3", "#!"+filepath.Join(brewBin, "python3")+"\n")
		writeDoctorTestExecutable(t, sysBin, "python3", "#!/bin/sh\n")

		env := newTestDoctorEnv("darwin", map[string]string{
			"PATH": brewBin + ":" + sysBin,
		})
		services := []managedServiceSpec{
			{
				Kind:            serviceKindLaunchd,
				Name:            "local.goclaw.plist",
				Env:             map[string]string{"PATH": sysBin},
				HasExplicitPATH: true,
			},
		}

		res := checkManagedRuntimeTools(env, services)
		if res.Status != doctorWarn {
			t.Fatalf("Status = %s, want WARN (%s / %v)", res.Status, res.Summary, res.Details)
		}
		joined := strings.Join(res.Details, "\n")
		if !strings.Contains(joined, "python3 mismatch") || !strings.Contains(joined, "pip3 mismatch") {
			t.Errorf("details missing python3/pip3 mismatch:\n%s", joined)
		}
	})

	t.Run("flags LaunchAgent omitting EnvironmentVariables.PATH", func(t *testing.T) {
		root := t.TempDir()
		extraDir := filepath.Join(root, "homebrew", "bin")
		writeDoctorTestExecutable(t, extraDir, "python3", "#!/bin/sh\n")
		writeDoctorTestExecutable(t, extraDir, "pip3", "#!/bin/sh\n")

		env := newTestDoctorEnv("darwin", map[string]string{
			"PATH": extraDir + ":" + launchdDefaultPATH,
		})
		// Prevent inspecting real host /usr/bin tools so the test is hermetic.
		env.stat = func(p string) (os.FileInfo, error) {
			if strings.HasPrefix(p, root) {
				return os.Stat(p)
			}
			return nil, os.ErrNotExist
		}

		services := []managedServiceSpec{
			{
				Kind:            serviceKindLaunchd,
				Name:            "local.goclaw.plist",
				Env:             map[string]string{},
				HasExplicitPATH: false,
			},
		}

		res := checkManagedRuntimeTools(env, services)
		if res.Status != doctorWarn {
			t.Fatalf("Status = %s, want WARN (%s / %v)", res.Status, res.Summary, res.Details)
		}
		joined := strings.Join(res.Details, "\n")
		if !strings.Contains(joined, "omits EnvironmentVariables.PATH") {
			t.Errorf("details missing omitted PATH warning:\n%s", joined)
		}
	})

	t.Run("aligned service PATH with symlinked python3 passes cleanly", func(t *testing.T) {
		root := t.TempDir()
		realDir := filepath.Join(root, "real")
		linkDir := filepath.Join(root, "link")
		realPy := writeDoctorTestExecutable(t, realDir, "python3", "#!/bin/sh\n")
		realPip := writeDoctorTestExecutable(t, realDir, "pip3", "#!"+realPy+"\n")
		if err := os.MkdirAll(linkDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realPy, filepath.Join(linkDir, "python3")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := os.Symlink(realPip, filepath.Join(linkDir, "pip3")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}

		env := newTestDoctorEnv("darwin", map[string]string{
			"PATH": linkDir,
		})
		services := []managedServiceSpec{
			{
				Kind:            serviceKindLaunchd,
				Name:            "local.goclaw.plist",
				Env:             map[string]string{"PATH": realDir, "GOCLAW_DATA_DIR": filepath.Join(root, "data")},
				HasExplicitPATH: true,
			},
		}

		res := checkManagedRuntimeTools(env, services)
		if res.Status != doctorPass {
			t.Fatalf("Status = %s, want PASS (%s / %v)", res.Status, res.Summary, res.Details)
		}
	})

	t.Run("detects python3 and pip3 interpreter split including binary stub pip3", func(t *testing.T) {
		root := t.TempDir()
		dirA := filepath.Join(root, "a")
		dirB := filepath.Join(root, "b")
		pyA := writeDoctorTestExecutable(t, dirA, "python3", "#!/bin/sh\n")
		pyB := writeDoctorTestExecutable(t, dirB, "python3", "#!/bin/sh\n")

		// Case 1: pip3 shebang points to different python3 -> WARN
		writeDoctorTestExecutable(t, dirB, "pip3", "#!"+pyB+"\n")
		env := newTestDoctorEnv("darwin", map[string]string{"PATH": dirA + ":" + dirB})
		res := checkManagedRuntimeTools(env, nil)
		if res.Status != doctorWarn || !strings.Contains(strings.Join(res.Details, "\n"), "target different Python interpreters") {
			t.Fatalf("different shebang: Status=%s Details=%v", res.Status, res.Details)
		}

		// Case 2: pip3 is a binary Mach-O stub (no #! shebang) in different dir -> WARN
		writeDoctorTestExecutable(t, dirB, "pip3", "\xcf\xfa\xed\xfeBINARY_STUB")
		res = checkManagedRuntimeTools(env, nil)
		if res.Status != doctorWarn || !strings.Contains(strings.Join(res.Details, "\n"), "resolve from different directories") {
			t.Fatalf("binary stub pip3: Status=%s Details=%v", res.Status, res.Details)
		}

		// Case 3: pip3 shebang explicitly points to pyA -> PASS (no false positive)
		writeDoctorTestExecutable(t, dirB, "pip3", "#!"+pyA+"\n")
		res = checkManagedRuntimeTools(env, nil)
		if res.Status != doctorPass {
			t.Fatalf("matching shebang: Status=%s Details=%v", res.Status, res.Details)
		}

		// Case 4: pip3 uses #!/usr/bin/env python3 -> PASS (no false positive)
		writeDoctorTestExecutable(t, dirB, "pip3", "#!/usr/bin/env python3\n")
		res = checkManagedRuntimeTools(env, nil)
		if res.Status != doctorPass {
			t.Fatalf("env python3 shebang: Status=%s Details=%v", res.Status, res.Details)
		}
	})

	t.Run("warns when existing service runtime bin dir is missing from service PATH", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "bin")
		writeDoctorTestExecutable(t, binDir, "python3", "#!/bin/sh\n")
		writeDoctorTestExecutable(t, binDir, "pip3", "#!/bin/sh\n")

		rtDir := filepath.Join(root, "data", ".runtime")
		rtBin := filepath.Join(rtDir, "bin")
		if err := os.MkdirAll(rtBin, 0o755); err != nil {
			t.Fatal(err)
		}

		env := newTestDoctorEnv("linux", map[string]string{"PATH": binDir})
		services := []managedServiceSpec{
			{
				Kind:            serviceKindSystemd,
				Name:            "goclaw.service",
				Env:             map[string]string{"PATH": binDir, "RUNTIME_DIR": rtDir},
				HasExplicitPATH: true,
			},
		}

		res := checkManagedRuntimeTools(env, services)
		if res.Status != doctorWarn || !strings.Contains(strings.Join(res.Details, "\n"), "omits existing runtime bin dir") {
			t.Fatalf("Status=%s Details=%v", res.Status, res.Details)
		}
	})
}

// ---------------------------------------------------------------------------
// End-to-End Doctor Output Formatting Test
// ---------------------------------------------------------------------------

func TestRunDoctorToRendersManagedRuntimeSectionAndSummary(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.json")
	t.Setenv("GOCLAW_CONFIG", cfgPath)

	binDir := filepath.Join(tmp, "bin")
	writeDoctorTestExecutable(t, binDir, "python3", "#!/bin/sh\n")
	writeDoctorTestExecutable(t, binDir, "pip3", "#!/bin/sh\n")

	launchDir := filepath.Join(tmp, "LaunchAgents")
	if err := os.MkdirAll(launchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>local.goclaw</string>
  <key>Program</key><string>/Users/mini/goclaw/start-goclaw.sh</string>
</dict></plist>`
	if err := os.WriteFile(filepath.Join(launchDir, "local.goclaw.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}

	env := newTestDoctorEnv("darwin", map[string]string{
		"PATH":            binDir,
		"GOCLAW_DATA_DIR": "/app/data",
	})
	env.launchdDirs = []string{launchDir}
	env.hasEmbeddedUI = func() bool { return false }
	env.embeddedAssets = func() fs.FS { return nil }
	env.httpClient = nil

	var buf bytes.Buffer
	runDoctorTo(&buf, env)
	out := buf.String()

	for _, want := range []string{
		"Managed Runtime:",
		"[FAIL] Service Entrypoint:",
		"[WARN] Binary / Web UI:",
		"[WARN] Runtime Paths:",
		"[WARN] Runtime Tools:",
		"Doctor check complete (1 failure, 3 warnings).",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output missing %q:\n%s", want, out)
		}
	}
}
