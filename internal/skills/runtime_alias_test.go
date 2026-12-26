package skills

import (
	"context"
	"os/exec"
	"runtime"
	"slices"
	"testing"
	"time"
)

// fakeLookPath builds an exec.LookPath replacement backed by a fixed name->path
// map so alias resolution can be tested on any host.
func fakeLookPath(paths map[string]string) func(string) (string, error) {
	return func(name string) (string, error) {
		if path, ok := paths[name]; ok {
			return path, nil
		}
		return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
}

// TestRuntimeBinaryCandidates pins the alias table itself. It runs on every
// platform, which is what gives the Windows-only aliases Linux CI coverage.
func TestRuntimeBinaryCandidates(t *testing.T) {
	cases := []struct {
		label       string
		runtimeName string
		goos        string
		want        []string
	}{
		{"python3 on windows", "python3", "windows", []string{"python3", "python"}},
		{"pip3 on windows", "pip3", "windows", []string{"pip3", "pip"}},
		{"python3 on linux", "python3", "linux", []string{"python3"}},
		{"pip3 on darwin", "pip3", "darwin", []string{"pip3"}},
		{"node on windows", "node", "windows", []string{"node"}},
		{"npm on windows", "npm", "windows", []string{"npm"}},
		{"python on windows", "python", "windows", []string{"python"}},
		{"unknown binary on windows", "uv", "windows", []string{"uv"}},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			if got := runtimeBinaryCandidates(tc.runtimeName, tc.goos); !slices.Equal(got, tc.want) {
				t.Fatalf("runtimeBinaryCandidates(%q, %q) = %v, want %v", tc.runtimeName, tc.goos, got, tc.want)
			}
		})
	}
}

func TestResolveRuntimeBinary(t *testing.T) {
	cases := []struct {
		label   string
		name    string
		goos    string
		paths   map[string]string
		want    string
		wantErr bool
	}{
		{
			label: "windows python3 falls back to python",
			name:  "python3", goos: "windows",
			paths: map[string]string{"python": `C:\Python\python.exe`},
			want:  `C:\Python\python.exe`,
		},
		{
			label: "windows prefers python3 when both exist",
			name:  "python3", goos: "windows",
			paths: map[string]string{"python3": `C:\Python\python3.exe`, "python": `C:\Python\python.exe`},
			want:  `C:\Python\python3.exe`,
		},
		{
			label: "windows pip3 falls back to pip",
			name:  "pip3", goos: "windows",
			paths: map[string]string{"pip": `C:\Python\pip.exe`},
			want:  `C:\Python\pip.exe`,
		},
		{
			label: "linux python3 has no python alias",
			name:  "python3", goos: "linux",
			paths:   map[string]string{"python": "/usr/bin/python"},
			wantErr: true,
		},
		{
			label: "linux resolves canonical name",
			name:  "python3", goos: "linux",
			paths: map[string]string{"python3": "/usr/bin/python3"},
			want:  "/usr/bin/python3",
		},
		{
			label: "windows does not alias unrelated binaries",
			name:  "node", goos: "windows",
			paths:   map[string]string{"nodejs": `C:\node\nodejs.exe`},
			wantErr: true,
		},
		{
			label: "nothing resolves",
			name:  "python3", goos: "windows",
			paths:   map[string]string{},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			got, err := resolveRuntimeBinary(tc.name, tc.goos, fakeLookPath(tc.paths))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveRuntimeBinary(%q, %q) = %q, want error", tc.name, tc.goos, got)
				}
				if got != "" {
					t.Fatalf("resolveRuntimeBinary(%q, %q) returned %q with error, want empty", tc.name, tc.goos, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveRuntimeBinary(%q, %q) error = %v", tc.name, tc.goos, err)
			}
			if got != tc.want {
				t.Fatalf("resolveRuntimeBinary(%q, %q) = %q, want %q", tc.name, tc.goos, got, tc.want)
			}
		})
	}
}

func TestProbeCommand(t *testing.T) {
	t.Run("uses resolved alias", func(t *testing.T) {
		got := probeCommand("python3", "windows", fakeLookPath(map[string]string{"python": `C:\Python\python.exe`}))
		if got != `C:\Python\python.exe` {
			t.Fatalf("probeCommand = %q, want resolved python alias", got)
		}
	})
	t.Run("keeps canonical name when nothing resolves", func(t *testing.T) {
		got := probeCommand("python3", "windows", fakeLookPath(nil))
		if got != "python3" {
			t.Fatalf("probeCommand = %q, want python3 fallback", got)
		}
	})
}

// TestCheckPythonPackagesProbesResolvedInterpreter pins the probe wiring: the
// interpreter that actually runs is the one resolved through the alias table,
// not a literal "python3". Reverting the call site fails here on any host where
// the interpreter resolves to a path.
func TestCheckPythonPackagesProbesResolvedInterpreter(t *testing.T) {
	orig := runDepCheckCmd
	t.Cleanup(func() { runDepCheckCmd = orig })

	var gotName string
	runDepCheckCmd = func(ctx context.Context, name string, args []string, env []string, dir string) ([]byte, error) {
		gotName = name
		return nil, nil
	}
	checkPythonPackages([]string{"requests"}, "")

	want := pythonProbeCommand()
	if gotName != want {
		t.Fatalf("probe interpreter = %q, want resolved interpreter %q", gotName, want)
	}
}

// TestCheckPythonPackagesBySpecProbesResolvedInterpreter covers the find_spec
// fallback probe, which has its own interpreter call site.
func TestCheckPythonPackagesBySpecProbesResolvedInterpreter(t *testing.T) {
	orig := runDepCheckCmd
	t.Cleanup(func() { runDepCheckCmd = orig })

	var gotName string
	runDepCheckCmd = func(ctx context.Context, name string, args []string, env []string, dir string) ([]byte, error) {
		gotName = name
		return nil, nil
	}
	checkPythonPackagesBySpec([]string{"requests"}, nil, time.Second)

	want := pythonProbeCommand()
	if gotName != want {
		t.Fatalf("find_spec probe interpreter = %q, want resolved interpreter %q", gotName, want)
	}
}

// TestLookPathForDependencyWindowsAliases covers the dependency-manifest lookup
// used by CheckSkillDeps, including the pip3 alias that previously diverged
// from CheckRuntimes.
func TestLookPathForDependencyWindowsAliases(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only Python and pip aliases")
	}

	dir := isolatedRuntimePath(t)
	py := writeRuntimeLookupFixture(t, dir, "python")
	pip := writeRuntimeLookupFixture(t, dir, "pip")

	if got, err := lookPathForDependency("python3"); err != nil || got != py {
		t.Fatalf("lookPathForDependency(python3) = %q, %v; want %q", got, err, py)
	}
	if got, err := lookPathForDependency("pip3"); err != nil || got != pip {
		t.Fatalf("lookPathForDependency(pip3) = %q, %v; want %q", got, err, pip)
	}

	// The canonical name still wins when both are installed.
	py3 := writeRuntimeLookupFixture(t, dir, "python3")
	if got, err := lookPathForDependency("python3"); err != nil || got != py3 {
		t.Fatalf("lookPathForDependency(python3) = %q, %v; want %q", got, err, py3)
	}
}

func TestPipExecutable(t *testing.T) {
	origBinary, origLookPath := pipBinary, pipLookPath
	t.Cleanup(func() {
		pipBinary, pipLookPath = origBinary, origLookPath
	})

	t.Run("resolves through the hook", func(t *testing.T) {
		pipBinary = "pip3"
		pipLookPath = func(name string) (string, error) {
			if name == "pip3" {
				return "/opt/pip3", nil
			}
			return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
		}
		if got := pipExecutable(); got != "/opt/pip3" {
			t.Fatalf("pipExecutable = %q, want /opt/pip3", got)
		}
	})

	t.Run("falls back to the canonical name", func(t *testing.T) {
		pipBinary = "pip-definitely-not-installed"
		pipLookPath = func(name string) (string, error) {
			return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
		}
		if got := pipExecutable(); got != pipBinary {
			t.Fatalf("pipExecutable = %q, want %q", got, pipBinary)
		}
	})

	t.Run("falls back to the platform alias", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("Windows-only pip alias")
		}
		dir := isolatedRuntimePath(t)
		pipPath := writeRuntimeLookupFixture(t, dir, "pip")
		pipBinary = "pip3"
		pipLookPath = exec.LookPath
		if got := pipExecutable(); got != pipPath {
			t.Fatalf("pipExecutable = %q, want %q", got, pipPath)
		}
	})
}
