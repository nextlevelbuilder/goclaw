package skills

import "testing"

func TestSkillFrontmatterWithUTF8BOM(t *testing.T) {
	const content = "\ufeff---\nname: bom-skill\ndescription: saved with BOM\n---\nbody\n"

	name, description, _, _ := ParseSkillFrontmatter(content)
	if name != "bom-skill" || description != "saved with BOM" {
		t.Errorf("ParseSkillFrontmatter: name=%q description=%q", name, description)
	}
	if got, want := extractFrontmatter(content), "name: bom-skill\ndescription: saved with BOM"; got != want {
		t.Errorf("extractFrontmatter = %q, want %q", got, want)
	}
	if got, want := stripFrontmatter(content), "body\n"; got != want {
		t.Errorf("stripFrontmatter = %q, want %q", got, want)
	}
}
