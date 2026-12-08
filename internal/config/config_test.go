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
	os.WriteFile(global, []byte("max_browsers = 5\nvnc_bind = \"0.0.0.0\"\ninsecure = true\nupstream = \"http://alice:secret@127.0.0.1:8080\"\n"), 0o644)
	os.WriteFile(project, []byte("max_browsers = 2\nupstream = \"http://bob@127.0.0.1:8081\"\n"), 0o644)
	cfg, err := Load(Overrides{"stale_browser_timeout": 30, "insecure": false}, global, project)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxBrowsers != 2 || cfg.VNCBind != "0.0.0.0" || cfg.StaleBrowserTimeout != 30 || cfg.Insecure || cfg.Upstream != "http://bob@127.0.0.1:8081" {
		t.Fatalf("%+v", cfg)
	}
	if got := RedactUpstream("http://alice:secret@127.0.0.1:8080"); got != "http://alice:xxxxx@127.0.0.1:8080" {
		t.Fatalf("RedactUpstream = %q", got)
	}
	if got := RedactUpstream("http://bob@127.0.0.1:8081"); got != "http://bob@127.0.0.1:8081" {
		t.Fatalf("RedactUpstream user-only = %q", got)
	}
	if got := RedactUpstream(""); got != "" {
		t.Fatalf("RedactUpstream empty = %q", got)
	}
	cleared, err := Load(Overrides{"upstream": ""}, global, project)
	if err != nil || cleared.Upstream != "" {
		t.Fatalf("clear upstream via override: %+v %v", cleared, err)
	}
	os.WriteFile(project, []byte("max_browsers = true\n"), 0o644)
	_, err = Load(nil, global, project)
	if err == nil || !strings.Contains(err.Error(), "must be a non-negative integer, got True") {
		t.Fatalf("err %v", err)
	}
	os.WriteFile(project, []byte("insecure = \"yes\"\n"), 0o644)
	_, err = Load(nil, global, project)
	if err == nil || !strings.Contains(err.Error(), "must be a boolean, got 'yes'") {
		t.Fatalf("err %v", err)
	}
	os.WriteFile(project, []byte("upstream = \"socks5://127.0.0.1:1080\"\n"), 0o644)
	_, err = Load(nil, global, project)
	if err == nil || !strings.Contains(err.Error(), "unsupported upstream proxy scheme") {
		t.Fatalf("err %v", err)
	}
	os.WriteFile(project, []byte("typo = 1\n"), 0o644)
	_, err = Load(nil, global, project)
	if err == nil || !strings.Contains(err.Error(), "unknown config key 'typo'; valid keys: insecure, max_browsers, stale_browser_timeout, upstream, vnc_bind") || !strings.Contains(err.Error(), project) {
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
	applied, err := Apply(Defaults(), Overrides{"insecure": true, "upstream": "http://u:p@127.0.0.1:9000"}, "")
	if err != nil || !applied.Insecure || applied.Map()["upstream"] != "http://u:xxxxx@127.0.0.1:9000" {
		t.Fatalf("Apply = %+v %v", applied, err)
	}
	if _, err := Apply(Defaults(), Overrides{"insecure": true, "upstream": "127.0.0.1:9000"}, ""); err == nil {
		t.Fatal("Apply accepted schemeless upstream")
	}
}
