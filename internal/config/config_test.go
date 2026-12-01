package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadPrecedenceAndValidation(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "global.toml")
	project := filepath.Join(dir, "project.toml")
	os.WriteFile(global, []byte("max_browsers = 5\nvnc_bind = \"0.0.0.0\"\n"), 0o644)
	os.WriteFile(project, []byte("max_browsers = 2\n"), 0o644)
	cfg, err := Load(Overrides{"stale_browser_timeout": 30}, global, project)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxBrowsers != 2 || cfg.VNCBind != "0.0.0.0" || cfg.StaleBrowserTimeout != 30 {
		t.Fatalf("%+v", cfg)
	}
	os.WriteFile(project, []byte("max_browsers = true\n"), 0o644)
	_, err = Load(nil, global, project)
	if err == nil || !strings.Contains(err.Error(), "must be a non-negative integer, got True") {
		t.Fatalf("err %v", err)
	}
	os.WriteFile(project, []byte("typo = 1\n"), 0o644)
	_, err = Load(nil, global, project)
	if err == nil || !strings.Contains(err.Error(), "unknown config key 'typo'; valid keys: max_browsers, stale_browser_timeout, vnc_bind") || !strings.Contains(err.Error(), project) {
		t.Fatalf("err %v", err)
	}
	_, err = Load(Overrides{"vnc_bind": "localhost"}, global, "")
	if err == nil || !strings.Contains(err.Error(), "command line flag --vnc-bind") || !strings.Contains(err.Error(), "must be an IP address literal") {
		t.Fatalf("err %v", err)
	}
	os.WriteFile(global, []byte("max_browsers = \n"), 0o644)
	_, err = Load(nil, global, "")
	if err == nil || !strings.Contains(err.Error(), "invalid TOML") {
		t.Fatalf("err %v", err)
	}
	cfg, err = Load(nil, filepath.Join(dir, "missing"), filepath.Join(dir, "missing2"))
	if err != nil || cfg != Defaults() {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}
}
