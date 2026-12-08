package skills

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestImportToPipName(t *testing.T) {
	cases := []struct {
		importName string
		want       string
	}{
		{"cv2", "opencv-python"},
		{"PIL", "Pillow"},
		{"yaml", "pyyaml"},
		{"sklearn", "scikit-learn"},
		{"bs4", "beautifulsoup4"},
		{"dateutil", "python-dateutil"},
		{"dotenv", "python-dotenv"},
		{"pptx", "python-pptx"},
		{"docx", "python-docx"},
		{"attr", "attrs"},
		{"gi", "PyGObject"},
		{"psycopg2", "psycopg2-binary"},
		{"psycopg", "psycopg[binary]"},
		{"MySQLdb", "mysqlclient"},
		{"Crypto", "pycryptodome"},
		{"serial", "pyserial"},
		{"skimage", "scikit-image"},
		{"Levenshtein", "python-Levenshtein"},
		{"requests", "requests"},
		{"numpy", "numpy"},
		{"", ""},
	}
	for _, tc := range cases {
		t.Run(tc.importName, func(t *testing.T) {
			if got := importToPipName(tc.importName); got != tc.want {
				t.Errorf("importToPipName(%q) = %q, want %q", tc.importName, got, tc.want)
			}
		})
	}
}

func TestDepCheckTimeout(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		t.Setenv("GOCLAW_DEP_CHECK_TIMEOUT", "")
		if got := depCheckTimeout(); got != defaultDepCheckTimeout {
			t.Fatalf("depCheckTimeout() = %v, want %v", got, defaultDepCheckTimeout)
		}
	})
	t.Run("duration string", func(t *testing.T) {
		t.Setenv("GOCLAW_DEP_CHECK_TIMEOUT", "15s")
		if got := depCheckTimeout(); got != 15*time.Second {
			t.Fatalf("depCheckTimeout() = %v, want 15s", got)
		}
	})
	t.Run("integer seconds", func(t *testing.T) {
		t.Setenv("GOCLAW_DEP_CHECK_TIMEOUT", "20")
		if got := depCheckTimeout(); got != 20*time.Second {
			t.Fatalf("depCheckTimeout() = %v, want 20s", got)
		}
	})
	t.Run("invalid falls back to default", func(t *testing.T) {
		for _, bad := range []string{"0", "-5s", "abc"} {
			t.Setenv("GOCLAW_DEP_CHECK_TIMEOUT", bad)
			if got := depCheckTimeout(); got != defaultDepCheckTimeout {
				t.Errorf("depCheckTimeout(%q) = %v, want %v", bad, got, defaultDepCheckTimeout)
			}
		}
	})
}

func TestCheckPythonPackagesTimeoutFallsBackToSpecProbe(t *testing.T) {
	orig := runDepCheckCmd
	t.Cleanup(func() { runDepCheckCmd = orig })

	calls := 0
	runDepCheckCmd = func(ctx context.Context, name string, args []string, env []string, dir string) ([]byte, error) {
		calls++
		if calls == 1 {
			return nil, context.DeadlineExceeded
		}
		if len(args) < 2 || !strings.Contains(args[1], "importlib.util.find_spec") {
			t.Fatalf("expected find_spec fallback script, got args=%v", args)
		}
		return []byte("bs4\n"), nil
	}

	got := checkPythonPackages([]string{"anthropic", "bs4"}, "")
	if calls != 2 {
		t.Fatalf("expected 2 probe invocations, got %d", calls)
	}
	if len(got) != 1 || got[0] != "pip:beautifulsoup4" {
		t.Fatalf("checkPythonPackages() = %v, want [pip:beautifulsoup4]", got)
	}
}

func TestCheckPythonPackagesDoubleTimeoutDoesNotMarkMissing(t *testing.T) {
	orig := runDepCheckCmd
	t.Cleanup(func() { runDepCheckCmd = orig })

	runDepCheckCmd = func(ctx context.Context, name string, args []string, env []string, dir string) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}

	if got := checkPythonPackages([]string{"anthropic"}, ""); len(got) != 0 {
		t.Fatalf("checkPythonPackages() = %v, want nil/empty on timeout", got)
	}
}

func TestCheckPythonPackagesNonTimeoutErrorMarksAllMissing(t *testing.T) {
	orig := runDepCheckCmd
	t.Cleanup(func() { runDepCheckCmd = orig })

	runDepCheckCmd = func(ctx context.Context, name string, args []string, env []string, dir string) ([]byte, error) {
		return nil, errors.New("exit status 1")
	}

	got := checkPythonPackages([]string{"anthropic", "yaml"}, "")
	if len(got) != 2 || got[0] != "pip:anthropic" || got[1] != "pip:pyyaml" {
		t.Fatalf("checkPythonPackages() = %v, want [pip:anthropic pip:pyyaml]", got)
	}
}

func TestCheckNodePackagesTimeoutDoesNotMarkMissing(t *testing.T) {
	orig := runDepCheckCmd
	t.Cleanup(func() { runDepCheckCmd = orig })

	runDepCheckCmd = func(ctx context.Context, name string, args []string, env []string, dir string) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}

	if got := checkNodePackages([]string{"typescript"}, ""); len(got) != 0 {
		t.Fatalf("checkNodePackages() = %v, want nil/empty on timeout", got)
	}
}
