package e2e

// See ADR-0062, ADR-0063, ADR-0066, ADR-0068.

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/config"
	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func loadFrom(t *testing.T, dir, global, project string) config.Config {
	t.Helper()
	cfg, err := config.Load(filepath.Join(dir, global), filepath.Join(dir, project))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestConfigDefaultsWhenNoConfigExists(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := loadFrom(t, dir, "global.toml", "project.toml")
	if !reflect.DeepEqual(cfg, config.Defaults()) {
		t.Fatalf("%+v", cfg)
	}
}

func TestConfigProjectOverridesGlobal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "global.toml"), []byte("max_browsers = 7\nvnc_bind = \"10.0.0.1\"\nignore_hosts = [\"*.gvt1.com\"]\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "project.toml"), []byte("max_browsers = 2\nignore_hosts = [\"cdn.example.com\"]\n"), 0o644)
	cfg := loadFrom(t, dir, "global.toml", "project.toml")
	if cfg.MaxBrowsers != 2 || cfg.StaleBrowserTimeout != 0 || cfg.VNCBind != "10.0.0.1" || !reflect.DeepEqual(cfg.IgnoreHosts, []string{"cdn.example.com"}) {
		t.Fatalf("%+v", cfg)
	}
}

func TestConfigGlobalDefaultPathIsConfigHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ODDA_CONFIG_HOME", dir)
	os.WriteFile(filepath.Join(dir, "config.toml"), []byte("max_browsers = 9\n"), 0o644)
	cfg, err := config.Load("", filepath.Join(dir, "none.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxBrowsers != 9 {
		t.Fatalf("%+v", cfg)
	}
}

func TestConfigUnknownKeyFailsNamingFileAndKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	project := filepath.Join(dir, "project.toml")
	os.WriteFile(project, []byte("max_browser = 2\n"), 0o644)
	_, err := config.Load(filepath.Join(dir, "none.toml"), project)
	if err == nil {
		t.Fatal("unknown key accepted")
	}
	for _, want := range []string{project, "max_browser", "max_browsers", "ignore_hosts"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
}

func TestConfigInvalidTOMLFailsNamingFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	project := filepath.Join(dir, "project.toml")
	os.WriteFile(project, []byte("max_browsers = \n"), 0o644)
	_, err := config.Load(filepath.Join(dir, "none.toml"), project)
	if err == nil || !strings.Contains(err.Error(), project) {
		t.Fatalf("err %v", err)
	}
}

func TestConfigBadValuesFailNamingFileKeyAndValue(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	project := filepath.Join(dir, "project.toml")
	for _, bad := range []struct{ content, key, value string }{
		{"max_browsers = -1\n", "max_browsers", "-1"},
		{"max_browsers = \"lots\"\n", "max_browsers", "'lots'"},
		{"stale_browser_timeout = true\n", "stale_browser_timeout", "True"},
		{"vnc_bind = \"localhost\"\n", "vnc_bind", "'localhost'"},
		{"ignore_hosts = [\"https://example.com\"]\n", "ignore_hosts", "'https://example.com'"},
	} {
		os.WriteFile(project, []byte(bad.content), 0o644)
		_, err := config.Load(filepath.Join(dir, "none.toml"), project)
		if err == nil {
			t.Fatalf("%s: accepted", bad.content)
		}
		for _, want := range []string{project, bad.key, bad.value} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: error %q lacks %q", bad.content, err, want)
			}
		}
	}
}

func browserStates(h *Harness) map[string]string {
	states := map[string]string{}
	for _, r := range asList(h.Call("browser_list", map[string]any{})) {
		m := asMap(r)
		states[asStr(m["browser_id"])] = asStr(m["state"])
	}
	return states
}

func waitClosed(h *Harness, browserID string, deadline time.Duration) string {
	end := time.Now().Add(deadline)
	states := map[string]string{}
	for time.Now().Before(end) {
		states = browserStates(h)
		if states[browserID] == "closed" {
			return "closed"
		}
		time.Sleep(250 * time.Millisecond)
	}
	return states[browserID]
}

func TestMaxBrowsersBlocksAndRecovers(t *testing.T) {
	t.Parallel()
	h := StartWithConfig(t, "max_browsers = 1\n")
	bid, _ := h.OpenBrowser()
	if err := h.CallErr("browser_open", map[string]any{}); !strings.Contains(err, "Browser limit reached (1 open)") {
		t.Fatalf("second open: %q", err)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
	bid2, _ := h.OpenBrowser()
	if bid2 == bid {
		t.Fatalf("reopen reused id %s", bid)
	}
}

func TestMaxBrowsersZeroIsUnlimited(t *testing.T) {
	t.Parallel()
	h := StartWithConfig(t, "max_browsers = 0\n")
	bid, _ := h.OpenBrowser()
	bid2, _ := h.OpenBrowser()
	open := map[string]bool{}
	for id, state := range browserStates(h) {
		if state == "open" {
			open[id] = true
		}
	}
	if len(open) != 2 || !open[bid] || !open[bid2] {
		t.Fatalf("open browsers = %v, want exactly %s and %s", open, bid, bid2)
	}
}

func TestStaleBrowserAutoCloses(t *testing.T) {
	t.Parallel()
	h := StartWithConfig(t, "stale_browser_timeout = 1\n")
	bid, _ := h.OpenBrowser()
	if state := waitClosed(h, bid, 6*time.Second); state != "closed" {
		t.Fatalf("state = %q", state)
	}
}

func TestStaleCloseSparesTheTouchedBrowser(t *testing.T) {
	t.Parallel()
	h := StartWithConfig(t, "stale_browser_timeout = 10\n")
	touched, _ := h.OpenBrowser()
	idle, _ := h.OpenBrowser()
	end := time.Now().Add(18 * time.Second)
	for time.Now().Before(end) {
		h.Call("tabs_list", map[string]any{"browser_id": touched})
		if browserStates(h)[idle] == "closed" {
			break
		}
		time.Sleep(400 * time.Millisecond)
	}
	states := browserStates(h)
	if states[idle] != "closed" || states[touched] != "open" {
		t.Fatalf("states = %v", states)
	}
}

func TestVNCBindRidesConfig(t *testing.T) {
	t.Parallel()
	h := StartWithConfig(t, "vnc_bind = \"127.0.0.2\"\n")
	bid, _ := h.OpenBrowser()
	for _, r := range asList(h.Call("browser_list", map[string]any{})) {
		m := asMap(r)
		if asStr(m["browser_id"]) != bid {
			continue
		}
		if !strings.HasPrefix(asStr(m["novnc_url"]), "http://127.0.0.2:") || !strings.HasPrefix(asStr(m["vnc_url"]), "vnc://127.0.0.1:") {
			t.Fatalf("novnc_url = %q vnc_url = %q", m["novnc_url"], m["vnc_url"])
		}
		return
	}
	t.Fatalf("browser %s not listed", bid)
}

func TestStaleCloseSparesAnInFlightCall(t *testing.T) {
	t.Parallel()
	h := StartWithConfig(t, "stale_browser_timeout = 5\n")
	bid, tid := h.OpenBrowser()
	err := h.CallErr("wait_for", map[string]any{"browser_id": bid, "tab_id": tid, "expression": "0", "timeout": 12})
	if !strings.Contains(err, "Timeout after 12s") {
		t.Fatalf("wait_for: %q", err)
	}
	if browserStates(h)[bid] != "open" {
		t.Fatal("browser closed under an in-flight call")
	}
	if state := waitClosed(h, bid, 10*time.Second); state != "closed" {
		t.Fatalf("state = %q", state)
	}
}

func asStrings(v any) []string {
	xs := asList(v)
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = asStr(x)
	}
	return out
}

func TestConfigVerifyOriginTLSByDefaultAndLiveFlip(t *testing.T) {
	t.Parallel()
	h := StartStrict(t)
	dyn := e2efix.DynServer(t)
	cfg := asMap(h.Call("config_get", map[string]any{}))
	if cfg["insecure"] != false || cfg["upstream"] != "" {
		t.Fatalf("initial config_get = %v", cfg)
	}
	r := e2efix.Curl(t, dyn.TLSBase()+"/?body=strict-default", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout == "200" {
		t.Fatalf("self-signed origin succeeded under default verify mode: %+v", r)
	}
	h.WriteProjectConfig("insecure = true\n")
	res := h.ReloadConfig()
	if res["insecure"] != true || !reflect.DeepEqual(asStrings(res["changed"]), []string{"insecure"}) || !strings.Contains(asStr(res["note"]), "pooled origin connections were retired") {
		t.Fatalf("config_reload insecure=true: %v", res)
	}
	r = e2efix.Curl(t, dyn.TLSBase()+"/?body=insecure-flipped", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "200" {
		t.Fatalf("self-signed origin failed after insecure=true: %+v", r)
	}
	h.WriteProjectConfig("insecure = false\n")
	res = h.ReloadConfig()
	if res["insecure"] != false || !reflect.DeepEqual(asStrings(res["changed"]), []string{"insecure"}) || !strings.Contains(asStr(res["note"]), "pooled origin connections were retired") {
		t.Fatalf("config_reload insecure=false: %v", res)
	}
	r = e2efix.Curl(t, dyn.TLSBase()+"/?body=strict-restored", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout == "200" {
		t.Fatalf("self-signed origin succeeded after restoring verify mode: %+v", r)
	}
}

func TestConfigReloadLiveSessionValidationAndFallback(t *testing.T) {
	t.Parallel()
	h := StartWithConfig(t, "max_browsers = 1\nstale_browser_timeout = 0\n")

	noop := h.ReloadConfig()
	if len(asStrings(noop["changed"])) != 0 || noop["note"] != nil {
		t.Fatalf("no-op config_reload = %v", noop)
	}

	h.WriteProjectConfig("max_browsers = 5\nupstream = \"socks4://127.0.0.1:1080\"\n")
	if err := h.CallErr("config_reload", map[string]any{}); !strings.Contains(err, "unsupported upstream proxy scheme") {
		t.Fatalf("bad config_reload = %q", err)
	}
	if got := asMap(h.Call("config_get", map[string]any{})); asInt(got["max_browsers"]) != 1 {
		t.Fatalf("failed config_reload partially applied: %v", got)
	}

	h.WriteProjectConfig("max_browsers = 1\nstale_browser_timeout = 0\n")
	bid, _ := h.OpenBrowser()
	h.WriteProjectConfig("max_browsers = 2\nvnc_bind = \"127.0.0.2\"\n")
	res := h.ReloadConfig()
	if asInt(res["max_browsers"]) != 2 || res["vnc_bind"] != "127.0.0.2" || !reflect.DeepEqual(asStrings(res["changed"]), []string{"max_browsers", "vnc_bind"}) || !strings.Contains(asStr(res["note"]), "newly opened browsers") {
		t.Fatalf("live browser config_reload = %v", res)
	}
	bid2, _ := h.OpenBrowser()
	for _, row := range asList(h.Call("browser_list", map[string]any{})) {
		m := asMap(row)
		if asStr(m["browser_id"]) == bid2 && !strings.HasPrefix(asStr(m["novnc_url"]), "http://127.0.0.2:") {
			t.Fatalf("new browser did not use updated vnc_bind: %v", m)
		}
	}
	h.WriteProjectConfig("max_browsers = 2\nvnc_bind = \"127.0.0.2\"\nstale_browser_timeout = 1\n")
	res = h.ReloadConfig()
	if !reflect.DeepEqual(asStrings(res["changed"]), []string{"stale_browser_timeout"}) {
		t.Fatalf("stale timeout reload = %v", res)
	}
	if state := waitClosed(h, bid, 6*time.Second); state != "closed" {
		t.Fatalf("live stale_browser_timeout did not close %s: %q", bid, state)
	}
	if state := waitClosed(h, bid2, 6*time.Second); state != "closed" {
		t.Fatalf("live stale_browser_timeout did not close %s: %q", bid2, state)
	}

	h.WriteGlobalConfig("insecure = true\nmax_browsers = 4\n")
	h.RemoveProjectConfig()
	reverted := h.ReloadConfig()
	if asInt(reverted["max_browsers"]) != 4 || asInt(reverted["stale_browser_timeout"]) != 0 || reverted["vnc_bind"] != "127.0.0.1" {
		t.Fatalf("reverted config_reload = %v", reverted)
	}
	if !reflect.DeepEqual(asStrings(reverted["changed"]), []string{"max_browsers", "stale_browser_timeout", "vnc_bind"}) {
		t.Fatalf("reverted changed = %v", reverted["changed"])
	}
}

func TestConfigIgnoreHostsPassthroughAppendAndLiveToggle(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.WriteGlobalConfig("insecure = true\nignore_hosts = [\"*.gvt1.com\"]\n")
	h.WriteProjectConfig("append_ignore_hosts = [\"127.0.0.1\"]\n")
	dyn := e2efix.DynServer(t)
	plain := e2efix.FileServer(t, e2efix.FixturesDir())

	res := h.ReloadConfig()
	if !reflect.DeepEqual(asStrings(res["ignore_hosts"]), []string{"*.gvt1.com", "127.0.0.1"}) || !reflect.DeepEqual(asStrings(res["changed"]), []string{"ignore_hosts"}) {
		t.Fatalf("append_ignore_hosts reload = %v", res)
	}

	r := e2efix.Curl(t, dyn.TLSBase()+"/?body=ignored-https", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "200" {
		t.Fatalf("ignored HTTPS request failed: %+v", r)
	}
	r = e2efix.Curl(t, plain.Base()+"/index.html", h.ProxyURL(), "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "200" {
		t.Fatalf("ignored HTTP request failed: %+v", r)
	}
	if recs := h.Records(); len(recs) != 0 {
		t.Fatalf("ignored host produced flows: %+v", recs)
	}

	h.WriteProjectConfig("ignore_hosts = []\n")
	res = h.ReloadConfig()
	if len(asList(res["ignore_hosts"])) != 0 || !reflect.DeepEqual(asStrings(res["changed"]), []string{"ignore_hosts"}) || !strings.Contains(asStr(res["note"]), "ignore_hosts applies to new connections") {
		t.Fatalf("clear ignore_hosts = %v", res)
	}
	r = e2efix.Curl(t, dyn.TLSBase()+"/?body=captured-now", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "200" {
		t.Fatalf("post-clear HTTPS request failed: %+v", r)
	}
	if recs := h.Records(); len(recs) != 1 {
		t.Fatalf("expected 1 flow after clearing ignore_hosts, got %+v", recs)
	}
}

func TestMCPRejectsCLIFlagsAndArgs(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"mcp", "--insecure"},
		{"mcp", "--max-browsers", "1"},
		{"mcp", "unexpected"},
	} {
		out, err := exec.Command(binPath, args...).CombinedOutput()
		if err == nil {
			t.Fatalf("odda %v exited 0; output=%s", args, out)
		}
	}
}
