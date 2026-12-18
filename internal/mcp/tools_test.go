package mcp

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigPathsAndReloadDescription(t *testing.T) {
	st := &State{
		CfgHome: filepath.Join("/tmp", "cfg-home"),
		DataDir: filepath.Join("/tmp", "work", ".odda"),
	}
	wantGlobal := filepath.Join("/tmp", "cfg-home", "config.toml")
	wantProject := filepath.Join("/tmp", "work", ".odda", "config.toml")
	if got := st.GlobalConfigPath(); got != wantGlobal {
		t.Fatalf("GlobalConfigPath() = %q, want %q", got, wantGlobal)
	}
	if got := st.ProjectConfigPath(); got != wantProject {
		t.Fatalf("ProjectConfigPath() = %q, want %q", got, wantProject)
	}

	desc := configReloadDescription(st)
	for _, want := range []string{
		wantGlobal,
		wantProject,
		"skill://odda/config.md",
		"max_browsers",
		"stale_browser_timeout",
		"vnc_bind",
		"without explicit user permission",
	} {
		if !strings.Contains(desc, want) {
			t.Fatalf("configReloadDescription missing %q:\n%s", want, desc)
		}
	}
}
