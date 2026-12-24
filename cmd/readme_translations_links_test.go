package cmd

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Regression for #1848: relative images/links in translated READMEs must resolve.
func TestTranslatedReadmesRelativeTargetsExist(t *testing.T) {
	dir := filepath.Join("..", "_readmes")
	files, err := filepath.Glob(filepath.Join(dir, "README.*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no translated READMEs found in %s: %v", dir, err)
	}

	imgRe := regexp.MustCompile(`<img[^>]+src="([^"]+)"`)
	linkRe := regexp.MustCompile(`\]\(([^)\s]+)\)`)

	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var targets []string
		for _, m := range imgRe.FindAllStringSubmatch(string(data), -1) {
			targets = append(targets, m[1])
		}
		for _, m := range linkRe.FindAllStringSubmatch(string(data), -1) {
			targets = append(targets, m[1])
		}
		for _, tgt := range targets {
			if strings.Contains(tgt, "://") || strings.HasPrefix(tgt, "#") || strings.HasPrefix(tgt, "mailto:") {
				continue
			}
			p := tgt
			if i := strings.IndexAny(p, "#?"); i >= 0 {
				p = p[:i]
			}
			if p == "" {
				continue
			}
			if u, err := url.PathUnescape(p); err == nil {
				p = u
			}
			if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
				t.Errorf("%s: broken relative target %q", filepath.Base(f), tgt)
			}
		}
	}
}
