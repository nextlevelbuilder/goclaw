package skills

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const defaultDepCheckTimeout = 30 * time.Second

// depCheckTimeout returns the timeout for skill dependency checks.
// Configurable via GOCLAW_DEP_CHECK_TIMEOUT (Go duration like "15s" or positive
// integer seconds like "15"). Falls back to defaultDepCheckTimeout when unset
// or invalid.
func depCheckTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("GOCLAW_DEP_CHECK_TIMEOUT"))
	if raw == "" {
		return defaultDepCheckTimeout
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return defaultDepCheckTimeout
}

// runDepCheckCmd executes a dependency probe command. Overridable in tests.
var runDepCheckCmd = func(ctx context.Context, name string, args []string, env []string, dir string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if env != nil {
		cmd.Env = env
	}
	if dir != "" {
		cmd.Dir = dir
	}
	return cmd.Output()
}

// CheckSkillDeps verifies all dependencies in a manifest are available.
// Returns (ok, missing) where missing lists unavailable dependencies.
// For Python packages, sets PYTHONPATH=ScriptsDir so local modules and stdlib
// are resolved natively — only truly missing pip packages are reported.
func CheckSkillDeps(m *SkillManifest) (bool, []string) {
	if m == nil || m.IsEmpty() {
		return true, nil
	}
	ensureNpmGlobalEnv()

	var missing []string

	// Check system binaries. Windows commonly exposes the Python 3
	// interpreter as `python`, while Unix distributions conventionally use
	// `python3`; treat those names as aliases for this runtime dependency.
	for _, bin := range m.Requires {
		if _, err := lookPathForDependency(bin); err != nil {
			missing = append(missing, bin)
		}
	}

	// Check Python packages via import with PYTHONPATH set.
	// If no Python interpreter is resolvable, skip per-package listing — the
	// missing "python3" binary is already reported via m.Requires and is the
	// root cause.
	if len(m.RequiresPython) > 0 {
		if _, err := pythonCommand(); err == nil {
			missing = append(missing, checkPythonPackages(m.RequiresPython, m.ScriptsDir)...)
		}
	}

	// Check Node packages.
	// If node binary is absent, skip per-package listing for the same reason.
	if len(m.RequiresNode) > 0 {
		if _, err := exec.LookPath("node"); err == nil {
			missing = append(missing, checkNodePackages(m.RequiresNode, m.ScriptsDir)...)
		}
	}

	return len(missing) == 0, missing
}

// lookPathForDependency resolves a runtime dependency name to its executable
// path. Windows commonly exposes the Python 3 interpreter as `python`, while
// Unix distributions conventionally use `python3`; treat those names as
// aliases so a Windows host without a `python3` shim still reports the
// interpreter as present.
func lookPathForDependency(name string) (string, error) {
	if name == "python3" && runtime.GOOS == "windows" {
		if path, err := exec.LookPath("python3"); err == nil {
			return path, nil
		}
		return exec.LookPath("python")
	}
	return exec.LookPath(name)
}

// pythonCommand returns the absolute path of the Python 3 interpreter,
// honouring the `python3` -> `python` alias on Windows.
func pythonCommand() (string, error) {
	return lookPathForDependency("python3")
}

// pythonProbeCommand returns the interpreter path that dependency probes must
// execute. The resolved absolute path is what actually runs, so the Windows
// `python3` -> `python` alias never silently degrades back to a literal
// "python3" that does not exist. When no interpreter resolves at all, the
// historical "python3" name is kept so the probe still runs and surfaces the
// real execution error.
func pythonProbeCommand() string {
	if python, err := pythonCommand(); err == nil {
		return python
	}
	return "python3"
}

// checkPythonPackages checks which Python import names are importable.
// Sets PYTHONPATH=scriptsDir so local modules resolve natively (no false positives).
// Returns missing deps as "pip:<pip-package-name>".
func checkPythonPackages(importNames []string, scriptsDir string) []string {
	if len(importNames) == 0 {
		return nil
	}

	// Build a script that tries each import and prints failures
	var sb strings.Builder
	for _, name := range importNames {
		sb.WriteString(fmt.Sprintf("try:\n import %s\nexcept ImportError:\n print(%q)\n", name, name))
	}

	timeout := depCheckTimeout()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	env := pythonCheckEnv(scriptsDir)
	out, err := runDepCheckCmd(ctx, pythonProbeCommand(), []string{"-c", sb.String()}, env, "")
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			slog.Warn("skills: python dep check timed out, falling back to find_spec probe",
				"timeout", timeout, "packages", importNames)
			return checkPythonPackagesBySpec(importNames, env, timeout)
		}
		// Python itself failed — all packages are missing
		var missing []string
		for _, name := range importNames {
			missing = append(missing, "pip:"+importToPipName(name))
		}
		return missing
	}

	return parseMissingPythonOutput(out)
}

func pythonCheckEnv(scriptsDir string) []string {
	if scriptsDir == "" {
		return nil
	}
	// PYTHONPATH lets Python find local modules in scriptsDir — stdlib and local dirs
	// resolve natively, so only truly missing pip packages produce ImportError.
	// We filter the existing PYTHONPATH from os.Environ() to avoid duplicate-key issues
	// (on Linux, getenv() returns the first match, so appending would be silently ignored).
	pythonpath := scriptsDir
	if existing := os.Getenv("PYTHONPATH"); existing != "" {
		pythonpath = existing + ":" + scriptsDir
	}
	baseEnv := make([]string, 0, len(os.Environ())+1)
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "PYTHONPATH=") {
			baseEnv = append(baseEnv, e)
		}
	}
	return append(baseEnv, "PYTHONPATH="+pythonpath)
}

// checkPythonPackagesBySpec checks package availability via importlib.util.find_spec,
// which locates installed packages without executing heavy module-level imports.
// If the fallback probe also times out, it returns nil so slow hosts do not
// falsely archive skills with installed dependencies.
func checkPythonPackagesBySpec(importNames []string, env []string, timeout time.Duration) []string {
	var sb strings.Builder
	sb.WriteString("import importlib.util\n")
	for _, name := range importNames {
		sb.WriteString(fmt.Sprintf("try:\n spec = importlib.util.find_spec(%q)\nexcept (ImportError, ValueError):\n spec = None\nif spec is None:\n print(%q)\n", name, name))
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	out, err := runDepCheckCmd(ctx, pythonProbeCommand(), []string{"-c", sb.String()}, env, "")
	if err != nil {
		slog.Warn("skills: python find_spec fallback probe failed; treating deps as unknown rather than missing",
			"error", err, "packages", importNames)
		return nil
	}
	return parseMissingPythonOutput(out)
}

func parseMissingPythonOutput(out []byte) []string {
	var missing []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			missing = append(missing, "pip:"+importToPipName(line))
		}
	}
	return missing
}

// checkNodePackages checks which Node packages are resolvable.
// Sets CWD to scriptsDir so local require() calls resolve correctly.
func checkNodePackages(packages []string, scriptsDir string) []string {
	if len(packages) == 0 {
		return nil
	}

	var sb strings.Builder
	for _, pkg := range packages {
		sb.WriteString(fmt.Sprintf("try{require.resolve('%s')}catch(e){console.log(%q)}\n", pkg, pkg))
	}

	timeout := depCheckTimeout()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	out, err := runDepCheckCmd(ctx, "node", []string{"-e", sb.String()}, npmCommandEnv(), scriptsDir)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			slog.Warn("skills: node dep check timed out; treating deps as unknown rather than missing",
				"timeout", timeout, "packages", packages)
			return nil
		}
		var missing []string
		for _, pkg := range packages {
			missing = append(missing, "npm:"+pkg)
		}
		return missing
	}

	var missing []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			missing = append(missing, "npm:"+line)
		}
	}
	return missing
}

// importToPipName maps Python import names to their pip package names when they differ.
var importToPipName = func(importName string) string {
	m := map[string]string{
		"cv2":         "opencv-python",
		"PIL":         "Pillow",
		"yaml":        "pyyaml",
		"sklearn":     "scikit-learn",
		"bs4":         "beautifulsoup4",
		"dateutil":    "python-dateutil",
		"dotenv":      "python-dotenv",
		"pptx":        "python-pptx",
		"docx":        "python-docx",
		"attr":        "attrs",
		"gi":          "PyGObject",
		"psycopg2":    "psycopg2-binary",
		"psycopg":     "psycopg[binary]",
		"MySQLdb":     "mysqlclient",
		"Crypto":      "pycryptodome",
		"serial":      "pyserial",
		"skimage":     "scikit-image",
		"Levenshtein": "python-Levenshtein",
	}
	if pip, ok := m[importName]; ok {
		return pip
	}
	return importName
}

// FormatMissing formats a missing deps list into a human-readable string.
func FormatMissing(missing []string) string {
	return strings.Join(missing, ", ")
}
