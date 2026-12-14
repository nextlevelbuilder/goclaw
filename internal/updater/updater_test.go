package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// The update must not depend on the OS temp dir: it may be on another volume
// than the app, where os.Rename fails.
func TestApplyUpdateStagesNextToApp(t *testing.T) {
	var winAsset bytes.Buffer
	zw := zip.NewWriter(&winAsset)
	w, err := zw.Create("goclaw-lite.exe")
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("new"))
	zw.Close()

	var macAsset bytes.Buffer
	gz := gzip.NewWriter(&macAsset)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "goclaw-lite.app/bin", Typeflag: tar.TypeReg, Mode: 0o755, Size: 3})
	tw.Write([]byte("new"))
	tw.Close()
	gz.Close()

	for _, tc := range []struct {
		goos, app, binary string
		asset             []byte
	}{
		{"windows", "goclaw-lite.exe", "goclaw-lite.exe", winAsset.Bytes()},
		{"darwin", "GoClaw Lite.app", "GoClaw Lite.app/bin", macAsset.Bytes()},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			dir := t.TempDir()
			binary := filepath.Join(dir, tc.binary)
			if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(binary, []byte("old"), 0o755); err != nil {
				t.Fatal(err)
			}

			// Make the OS temp dir unusable (TMPDIR on Unix, TMP/TEMP on Windows).
			missing := filepath.Join(dir, "missing")
			for _, env := range []string{"TMPDIR", "TMP", "TEMP"} {
				t.Setenv(env, missing)
			}

			if err := applyUpdate(tc.goos, bytes.NewReader(tc.asset), filepath.Join(dir, tc.app)); err != nil {
				t.Fatalf("applyUpdate: %v", err)
			}
			got, err := os.ReadFile(binary)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != "new" {
				t.Fatalf("binary = %q, want %q", got, "new")
			}
			if left, _ := filepath.Glob(filepath.Join(dir, ".goclaw-update-*")); len(left) != 0 {
				t.Fatalf("staging dir left behind: %v", left)
			}
		})
	}
}
