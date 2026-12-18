package skills

import (
	"slices"
	"strings"
	"testing"
)

func TestSingleOddaSkillBundle(t *testing.T) {
	all, err := All()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("All() returned %d skills, want 1: %+v", len(all), all)
	}
	sk := all[0]
	if sk.URI != "skill://odda/SKILL.md" {
		t.Fatalf("skill URI = %q, want skill://odda/SKILL.md", sk.URI)
	}
	if sk.Frontmatter["name"] != "odda" {
		t.Fatalf("frontmatter name = %v, want odda", sk.Frontmatter["name"])
	}
	desc, _ := sk.Frontmatter["description"].(string)
	if desc == "" {
		t.Fatal("frontmatter description is empty")
	}

	gotURIs := make([]string, len(sk.Resources))
	for i, r := range sk.Resources {
		gotURIs[i] = r.URI
	}
	wantURIs := []string{
		"skill://odda/SKILL.md",
		"skill://odda/config.md",
		"skill://odda/proxy-script.md",
		"skill://odda/rule.md",
		"skill://odda/userscript.md",
	}
	if !slices.Equal(gotURIs, wantURIs) {
		t.Fatalf("resources = %v, want %v", gotURIs, wantURIs)
	}

	if got, ok := Get("skill://odda/SKILL.md"); !ok || got.URI != sk.URI {
		t.Fatalf("Get(skill://odda/SKILL.md) = %+v, %v", got, ok)
	}
	for _, oldURI := range []string{"skill://userscript/SKILL.md", "skill://proxy-script/SKILL.md", "skill://rule/SKILL.md"} {
		if _, ok := Get(oldURI); ok {
			t.Fatalf("old skill %q still registered", oldURI)
		}
	}

	skillBody, mime, ok := Read("skill://odda/SKILL.md")
	if !ok || mime != "text/markdown" {
		t.Fatalf("Read(SKILL.md) = ok:%v mime:%q", ok, mime)
	}
	for _, ref := range []string{"config.md", "userscript.md", "proxy-script.md", "rule.md"} {
		if !strings.Contains(string(skillBody), ref) {
			t.Fatalf("SKILL.md missing link to %q", ref)
		}
		body, m, ok := Read("skill://odda/" + ref)
		if !ok || m != "text/markdown" || len(body) == 0 {
			t.Fatalf("Read(%s) failed: ok=%v mime=%q len=%d", ref, ok, m, len(body))
		}
		if strings.HasPrefix(string(body), "---\n") {
			t.Fatalf("reference file %s should not carry YAML frontmatter", ref)
		}
	}

	cfgBody, _, _ := Read("skill://odda/config.md")
	for _, kw := range []string{"config_reload", "append_ignore_hosts", "ignore_hosts", "upstream", "max_browsers", "stale_browser_timeout", "vnc_bind"} {
		if !strings.Contains(string(cfgBody), kw) {
			t.Fatalf("config.md missing %q", kw)
		}
	}
}
