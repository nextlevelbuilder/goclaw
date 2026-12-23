package tools

import (
	"path/filepath"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/bootstrap"
)

func TestIsContextFileWorkspaceBoundary(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")

	tests := []struct {
		name string
		path string
		want bool
	}{
		{"workspace root", filepath.Join(workspace, bootstrap.SoulFile), true},
		{"per-user subdirectory", filepath.Join(workspace, "user-1", bootstrap.SoulFile), true},
		{"subdirectory starting with dots", filepath.Join(workspace, "..data", bootstrap.SoulFile), true},
		{"sibling sharing the prefix", filepath.Join(root, "workspace-backup", bootstrap.SoulFile), false},
		{"nested under sibling", filepath.Join(root, "workspace2", "user-1", bootstrap.SoulFile), false},
		{"parent directory", filepath.Join(root, bootstrap.SoulFile), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, got := isContextFile(tt.path, workspace); got != tt.want {
				t.Errorf("isContextFile(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}
