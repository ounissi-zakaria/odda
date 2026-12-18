package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLoadPrecedenceAndValidation(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "global.toml")
	project := filepath.Join(dir, "project.toml")
	os.WriteFile(global, []byte("max_browsers = 5\nvnc_bind = \"0.0.0.0\"\ninsecure = true\nupstream = \"http://alice:secret@127.0.0.1:8080\"\nignore_hosts = [\"*.GVT1.com\", \"data.winudf.com\", \"*.gvt1.com\"]\n"), 0o644)
	os.WriteFile(project, []byte("max_browsers = 2\nupstream = \"http://bob@127.0.0.1:8081\"\nignore_hosts = [\"cdn.example.com\"]\n"), 0o644)
	cfg, err := Load(global, project)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxBrowsers != 2 || cfg.VNCBind != "0.0.0.0" || !cfg.Insecure || cfg.Upstream != "http://bob@127.0.0.1:8081" || !slices.Equal(cfg.IgnoreHosts, []string{"cdn.example.com"}) {
		t.Fatalf("%+v", cfg)
	}
	onlyGlobal, err := Load(global, filepath.Join(dir, "missing.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(onlyGlobal.IgnoreHosts, []string{"*.gvt1.com", "data.winudf.com"}) {
		t.Fatalf("normalized/deduped global ignore_hosts = %v", onlyGlobal.IgnoreHosts)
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
	os.WriteFile(project, []byte("max_browsers = true\n"), 0o644)
	_, err = Load(global, project)
	if err == nil || !strings.Contains(err.Error(), "must be a non-negative integer, got True") {
		t.Fatalf("err %v", err)
	}
	os.WriteFile(project, []byte("insecure = \"yes\"\n"), 0o644)
	_, err = Load(global, project)
	if err == nil || !strings.Contains(err.Error(), "must be a boolean, got 'yes'") {
		t.Fatalf("err %v", err)
	}
	os.WriteFile(project, []byte("upstream = \"socks4://127.0.0.1:1080\"\n"), 0o644)
	_, err = Load(global, project)
	if err == nil || !strings.Contains(err.Error(), "unsupported upstream proxy scheme") {
		t.Fatalf("err %v", err)
	}
	os.WriteFile(project, []byte("typo = 1\n"), 0o644)
	_, err = Load(global, project)
	if err == nil || !strings.Contains(err.Error(), "unknown config key 'typo'; valid keys: append_ignore_hosts, ignore_hosts, insecure, max_browsers, stale_browser_timeout, upstream, vnc_bind") || !strings.Contains(err.Error(), project) {
		t.Fatalf("err %v", err)
	}
	os.WriteFile(global, []byte("max_browsers = \n"), 0o644)
	_, err = Load(global, "")
	if err == nil || !strings.Contains(err.Error(), "invalid TOML") {
		t.Fatalf("err %v", err)
	}
	cfg, err = Load(filepath.Join(dir, "missing"), filepath.Join(dir, "missing2"))
	if err != nil || !reflect.DeepEqual(cfg, Defaults()) {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}
	applied, err := Apply(Defaults(), Overrides{"insecure": true, "upstream": "http://u:p@127.0.0.1:9000", "ignore_hosts": []string{"*.GVT1.com", "127.0.0.1", "2001:0DB8::1"}}, "")
	if err != nil || !applied.Insecure || applied.Map()["upstream"] != "http://u:xxxxx@127.0.0.1:9000" || !slices.Equal(applied.IgnoreHosts, []string{"*.gvt1.com", "127.0.0.1", "2001:db8::1"}) {
		t.Fatalf("Apply = %+v %v", applied, err)
	}
	cleared, err := Apply(applied, Overrides{"upstream": "", "ignore_hosts": []string{}}, "")
	if err != nil || cleared.Upstream != "" || len(cleared.IgnoreHosts) != 0 || cleared.IgnoreHosts == nil {
		t.Fatalf("clear via Apply: %+v %v", cleared, err)
	}
	if _, err := Apply(Defaults(), Overrides{"insecure": true, "upstream": "127.0.0.1:9000"}, ""); err == nil {
		t.Fatal("Apply accepted schemeless upstream")
	}
}

func TestIgnoreHostsValidationAndMatching(t *testing.T) {
	for _, bad := range []any{
		"example.com",
		[]any{123},
		[]string{""},
		[]string{" "},
		[]string{"example.com "},
		[]string{"https://example.com"},
		[]string{"example.com/path"},
		[]string{"example.com?a=1"},
		[]string{"example.com:443"},
		[]string{"[::1]"},
		[]string{"[::1]:443"},
		[]string{"*"},
		[]string{"*."},
		[]string{"*.*"},
		[]string{"*.a.*.com"},
		[]string{"img*.example.com"},
		[]string{"*example.com"},
		[]string{"*.127.0.0.1"},
		[]string{".example.com"},
		[]string{"example.com."},
		[]string{"a..b.com"},
		[]string{"-foo.com"},
		[]string{"foo-.com"},
		[]string{"-"},
		[]string{"*.-foo.com"},
		[]string{"fe80::1%eth0"},
		[]string{"bad!host.com"},
	} {
		if _, err := Apply(Defaults(), Overrides{"ignore_hosts": bad}, ""); err == nil {
			t.Fatalf("Apply accepted invalid ignore_hosts %#v", bad)
		}
	}
	if _, err := NormalizeIgnoreHost("-foo.com"); err == nil || !strings.Contains(err.Error(), "starting or ending with '-'") {
		t.Fatalf("hyphen error = %v", err)
	}
	if _, err := NormalizeIgnoreHost("fe80::1%eth0"); err == nil || !strings.Contains(err.Error(), "zone identifier") {
		t.Fatalf("zone error = %v", err)
	}

	patterns := []string{"*.gvt1.com", "data.winudf.com", "127.0.0.1", "2001:db8::1"}
	for _, match := range []string{
		"edgedl.me.gvt1.com",
		"A.GVT1.COM",
		"sub.gvt1.com.",
		"data.winudf.com",
		"DATA.WINUDF.COM",
		"127.0.0.1",
		"2001:0DB8::1",
		"[2001:db8::1]",
	} {
		if !MatchIgnoreHost(patterns, match) {
			t.Fatalf("MatchIgnoreHost(%q) = false, want true", match)
		}
	}
	for _, miss := range []string{
		"",
		"gvt1.com",
		"notgvt1.com",
		"a.data.winudf.com",
		"winudf.com",
		"127.0.0.2",
		"::1",
	} {
		if MatchIgnoreHost(patterns, miss) {
			t.Fatalf("MatchIgnoreHost(%q) = true, want false", miss)
		}
	}
}

func TestParseUpstreamSOCKS5(t *testing.T) {
	max255 := strings.Repeat("a", 255)
	over256 := strings.Repeat("a", 256)
	for _, valid := range []string{
		"socks5://127.0.0.1:1080",
		"socks5h://127.0.0.1:9050",
		"SOCKS5://[::1]:1080",
		"SOCKS5H://proxy.internal:1080",
		"socks5://alice:secret@127.0.0.1:1080",
		"socks5h://alice@127.0.0.1:1080",
		"socks5://alice:@127.0.0.1:1080",
		"socks5://" + max255 + ":" + max255 + "@127.0.0.1:1080",
	} {
		if _, err := ParseUpstream(valid); err != nil {
			t.Fatalf("ParseUpstream(%q) failed: %v", valid, err)
		}
	}
	if got := RedactUpstream("socks5://alice:secret@127.0.0.1:1080"); got != "socks5://alice:xxxxx@127.0.0.1:1080" {
		t.Fatalf("RedactUpstream socks5 = %q", got)
	}
	if got := RedactUpstream("socks5h://alice@127.0.0.1:1080"); got != "socks5h://alice@127.0.0.1:1080" {
		t.Fatalf("RedactUpstream socks5h user-only = %q", got)
	}
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"socks4://127.0.0.1:1080", "unsupported upstream proxy scheme"},
		{"socks4a://127.0.0.1:1080", "unsupported upstream proxy scheme"},
		{"socks://127.0.0.1:1080", "unsupported upstream proxy scheme"},
		{"ftp://127.0.0.1:21", "unsupported upstream proxy scheme"},
		{"socks5://127.0.0.1", "explicit port"},
		{"socks5h://proxy.internal", "explicit port"},
		{"socks5://[::1]", "explicit port"},
		{"socks5://127.0.0.1:0", "invalid"},
		{"socks5://127.0.0.1:65536", "invalid"},
		{"socks5://127.0.0.1:abc", "invalid"},
		{"socks5://:secret@127.0.0.1:1080", "username"},
		{"socks5://:@127.0.0.1:1080", "username"},
		{"socks5://" + over256 + ":pass@127.0.0.1:1080", "255"},
		{"socks5://user:" + over256 + "@127.0.0.1:1080", "255"},
	} {
		if _, err := ParseUpstream(tc.raw); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("ParseUpstream(%q) = %v, want substring %q", tc.raw, err, tc.want)
		}
	}
	if _, err := ParseUpstream("socks5://alice:s3cr3t@127.0.0.1:abc"); err == nil || strings.Contains(err.Error(), "s3cr3t") || !strings.Contains(err.Error(), "alice:xxxxx") {
		t.Fatalf("malformed URL leaked password: %v", err)
	}
}

func TestAppendIgnoreHosts(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "global.toml")
	project := filepath.Join(dir, "project.toml")

	os.WriteFile(global, []byte("ignore_hosts = [\"*.gvt1.com\", \"data.winudf.com\"]\n"), 0o644)
	os.WriteFile(project, []byte("append_ignore_hosts = [\"CDN.example.com\", \"*.GVT1.com\", \"metrics.example.com\"]\n"), 0o644)
	cfg, err := Load(global, project)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"*.gvt1.com", "data.winudf.com", "cdn.example.com", "metrics.example.com"}
	if !slices.Equal(cfg.IgnoreHosts, want) {
		t.Fatalf("project append_ignore_hosts = %v, want %v", cfg.IgnoreHosts, want)
	}

	os.WriteFile(global, []byte("append_ignore_hosts = [\"*.gvt1.com\"]\n"), 0o644)
	os.WriteFile(project, []byte("append_ignore_hosts = [\"cdn.example.com\"]\n"), 0o644)
	cfg, err = Load(global, project)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.IgnoreHosts, []string{"*.gvt1.com", "cdn.example.com"}) {
		t.Fatalf("global + project append_ignore_hosts = %v", cfg.IgnoreHosts)
	}

	os.WriteFile(global, []byte("ignore_hosts = [\"global.example.com\"]\n"), 0o644)
	os.WriteFile(project, []byte("ignore_hosts = [\"base.example.com\"]\nappend_ignore_hosts = [\"extra.example.com\", \"BASE.example.com\"]\n"), 0o644)
	for range 20 {
		cfg, err = Load(global, project)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(cfg.IgnoreHosts, []string{"base.example.com", "extra.example.com"}) {
			t.Fatalf("same-file ignore_hosts + append_ignore_hosts = %v", cfg.IgnoreHosts)
		}
	}

	os.WriteFile(project, []byte("append_ignore_hosts = [\"https://bad.example.com\"]\n"), 0o644)
	if _, err := Load(global, project); err == nil || !strings.Contains(err.Error(), "append_ignore_hosts") {
		t.Fatalf("invalid append_ignore_hosts err = %v", err)
	}
	os.WriteFile(project, []byte("append_ignore_hosts = \"not-a-list\"\n"), 0o644)
	if _, err := Load(global, project); err == nil || !strings.Contains(err.Error(), "append_ignore_hosts") {
		t.Fatalf("non-list append_ignore_hosts err = %v", err)
	}
}

func TestConfigDiff(t *testing.T) {
	a := Defaults()
	b := Defaults()
	if got := Diff(a, b); got == nil || len(got) != 0 {
		t.Fatalf("no-op Diff = %#v, want empty non-nil slice", got)
	}

	b.MaxBrowsers = 5
	b.StaleBrowserTimeout = 60
	b.VNCBind = "0.0.0.0"
	b.Insecure = true
	b.Upstream = "socks5://alice:pass1@127.0.0.1:1080"
	b.IgnoreHosts = []string{"*.gvt1.com"}
	wantAll := []string{"ignore_hosts", "insecure", "max_browsers", "stale_browser_timeout", "upstream", "vnc_bind"}
	if got := Diff(a, b); !slices.Equal(got, wantAll) {
		t.Fatalf("all-changed Diff = %v, want %v", got, wantAll)
	}

	c := b
	c.Upstream = "socks5://alice:pass2@127.0.0.1:1080"
	if got := Diff(b, c); !slices.Equal(got, []string{"upstream"}) {
		t.Fatalf("password-only Diff = %v, want [upstream]", got)
	}
}
