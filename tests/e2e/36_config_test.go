package e2e

// See ADR-0062, ADR-0063.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/config"
	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func loadFrom(t *testing.T, overrides config.Overrides, dir, global, project string) config.Config {
	t.Helper()
	cfg, err := config.Load(overrides, filepath.Join(dir, global), filepath.Join(dir, project))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func seedProjectConfig(t *testing.T, content string) string {
	t.Helper()
	dataDir := t.TempDir()
	os.MkdirAll(filepath.Join(dataDir, ".odda"), 0o755)
	if err := os.WriteFile(filepath.Join(dataDir, ".odda", "config.toml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

func TestConfigDefaultsWhenNoConfigExists(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := loadFrom(t, nil, dir, "global.toml", "project.toml")
	if cfg.MaxBrowsers != 3 || cfg.StaleBrowserTimeout != 0 || cfg.VNCBind != "127.0.0.1" || cfg.Insecure || cfg.Upstream != "" {
		t.Fatalf("%+v", cfg)
	}
}

func TestConfigProjectOverridesGlobal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "global.toml"), []byte("max_browsers = 7\nvnc_bind = \"10.0.0.1\"\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "project.toml"), []byte("max_browsers = 2\n"), 0o644)
	cfg := loadFrom(t, nil, dir, "global.toml", "project.toml")
	if cfg.MaxBrowsers != 2 || cfg.StaleBrowserTimeout != 0 || cfg.VNCBind != "10.0.0.1" {
		t.Fatalf("%+v", cfg)
	}
}

func TestConfigCLIOverridesFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "project.toml"), []byte("vnc_bind = \"10.0.0.1\"\nstale_browser_timeout = 60\n"), 0o644)
	cfg := loadFrom(t, config.Overrides{"vnc_bind": "192.168.1.5", "stale_browser_timeout": 0}, dir, "global.toml", "project.toml")
	if cfg.MaxBrowsers != 3 || cfg.StaleBrowserTimeout != 0 || cfg.VNCBind != "192.168.1.5" {
		t.Fatalf("%+v", cfg)
	}
}

func TestConfigGlobalDefaultPathIsConfigHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ODDA_CONFIG_HOME", dir)
	os.WriteFile(filepath.Join(dir, "config.toml"), []byte("max_browsers = 9\n"), 0o644)
	cfg, err := config.Load(nil, "", filepath.Join(dir, "none.toml"))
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
	_, err := config.Load(nil, filepath.Join(dir, "none.toml"), project)
	if err == nil {
		t.Fatal("unknown key accepted")
	}
	for _, want := range []string{project, "max_browser", "max_browsers"} {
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
	_, err := config.Load(nil, filepath.Join(dir, "none.toml"), project)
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
	} {
		os.WriteFile(project, []byte(bad.content), 0o644)
		_, err := config.Load(nil, filepath.Join(dir, "none.toml"), project)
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

func TestConfigCLIOverrideErrorNamesTheFlag(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, err := config.Load(config.Overrides{"vnc_bind": "localhost"}, filepath.Join(dir, "none.toml"), filepath.Join(dir, "none.toml"))
	if err == nil || !strings.Contains(err.Error(), "--vnc-bind") {
		t.Fatalf("err %v", err)
	}
}

func TestConfigNoneOverrideContributesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if cfg := loadFrom(t, config.Overrides{"max_browsers": nil, "vnc_bind": nil}, dir, "none.toml", "none.toml"); cfg != config.Defaults() {
		t.Fatalf("%+v", cfg)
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

func TestCLIFlagsOverrideProjectConfig(t *testing.T) {
	t.Parallel()
	dataDir := seedProjectConfig(t, "max_browsers = 2\nstale_browser_timeout = 0\n")
	h := StartSubprocess(t, dataDir, "--max-browsers", "1", "--stale-browser-timeout", "2", "--vnc-bind", "127.0.0.2")
	bid, _ := h.OpenBrowser()
	if err := h.CallErr("browser_open", map[string]any{}); !strings.Contains(err, "Browser limit reached (1 open)") {
		t.Fatalf("--max-browsers 1 not applied over max_browsers = 2: %q", err)
	}
	for _, r := range asList(h.Call("browser_list", map[string]any{})) {
		m := asMap(r)
		if asStr(m["browser_id"]) == bid && !strings.HasPrefix(asStr(m["novnc_url"]), "http://127.0.0.2:") {
			t.Fatalf("--vnc-bind not applied: novnc_url = %q", m["novnc_url"])
		}
	}
	if state := waitClosed(h, bid, 8*time.Second); state != "closed" {
		t.Fatalf("--stale-browser-timeout 2 not applied over 0: state = %q", state)
	}
	bid2, _ := h.OpenBrowser()
	if bid2 == bid {
		t.Fatalf("reopen reused id %s", bid)
	}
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
	res := asMap(h.Call("config_set", map[string]any{"insecure": true}))
	if res["insecure"] != true || !strings.Contains(asStr(res["note"]), "pooled origin connections were retired") {
		t.Fatalf("config_set insecure=true: %v", res)
	}
	r = e2efix.Curl(t, dyn.TLSBase()+"/?body=insecure-flipped", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "200" {
		t.Fatalf("self-signed origin failed after insecure=true: %+v", r)
	}
	res = asMap(h.Call("config_set", map[string]any{"insecure": false}))
	if res["insecure"] != false || !strings.Contains(asStr(res["note"]), "pooled origin connections were retired") {
		t.Fatalf("config_set insecure=false: %v", res)
	}
	r = e2efix.Curl(t, dyn.TLSBase()+"/?body=strict-restored", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout == "200" {
		t.Fatalf("self-signed origin succeeded after restoring verify mode: %+v", r)
	}
}

func TestConfigSetLiveSessionAndValidation(t *testing.T) {
	t.Parallel()
	h := StartWithConfig(t, "max_browsers = 1\nstale_browser_timeout = 0\n")
	if err := h.CallErr("config_set", map[string]any{}); !strings.Contains(err, "at least one config key") {
		t.Fatalf("empty config_set = %q", err)
	}
	if err := h.CallErr("config_set", map[string]any{"max_browsers": 5, "upstream": "socks5://127.0.0.1:1080"}); !strings.Contains(err, "unsupported upstream proxy scheme") {
		t.Fatalf("bad batch = %q", err)
	}
	if got := asMap(h.Call("config_get", map[string]any{})); asInt(got["max_browsers"]) != 1 {
		t.Fatalf("failed config_set partially applied: %v", got)
	}
	bid, _ := h.OpenBrowser()
	res := asMap(h.Call("config_set", map[string]any{"max_browsers": 2, "vnc_bind": "127.0.0.2"}))
	if asInt(res["max_browsers"]) != 2 || res["vnc_bind"] != "127.0.0.2" || !strings.Contains(asStr(res["note"]), "newly opened browsers") {
		t.Fatalf("live browser config_set = %v", res)
	}
	bid2, _ := h.OpenBrowser()
	for _, row := range asList(h.Call("browser_list", map[string]any{})) {
		m := asMap(row)
		if asStr(m["browser_id"]) == bid2 && !strings.HasPrefix(asStr(m["novnc_url"]), "http://127.0.0.2:") {
			t.Fatalf("new browser did not use updated vnc_bind: %v", m)
		}
	}
	h.Call("config_set", map[string]any{"stale_browser_timeout": 1})
	if state := waitClosed(h, bid, 6*time.Second); state != "closed" {
		t.Fatalf("live stale_browser_timeout did not close %s: %q", bid, state)
	}
	if state := waitClosed(h, bid2, 6*time.Second); state != "closed" {
		t.Fatalf("live stale_browser_timeout did not close %s: %q", bid2, state)
	}
}

func TestCLIFlagsInsecureAndUpstreamOverrideFiles(t *testing.T) {
	t.Parallel()
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := e2efix.ForwardProxy(t, logPath, "me:secret")
	upURL := "http://me:secret@127.0.0.1:" + strconv.Itoa(fp.Port)
	dataDir := seedProjectConfig(t, "insecure = false\nupstream = \"\"\n")
	h := StartSubprocess(t, dataDir, "--insecure", "--upstream", upURL)
	cfg := asMap(h.Call("config_get", map[string]any{}))
	if cfg["insecure"] != true || cfg["upstream"] != "http://me:xxxxx@127.0.0.1:"+strconv.Itoa(fp.Port) {
		t.Fatalf("CLI config_get = %v", cfg)
	}
	dyn := e2efix.DynServer(t)
	r := e2efix.Curl(t, dyn.TLSBase()+"/?body=cli-flags-ok", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "200" {
		t.Fatalf("CLI --insecure/--upstream request failed: %+v", r)
	}
	if len(upstreamLog(t, logPath)) == 0 {
		t.Fatal("traffic did not traverse CLI --upstream")
	}
}
