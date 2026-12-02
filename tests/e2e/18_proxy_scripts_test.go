package e2e

// See ADR-0018.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

const (
	psMinimal   = "function response(flow) {\n  // hook\n}\n"
	psAddheader = "function response(flow) {\n  flow.response.headers.set(\"x-odda-proxy-script\", \"fired\");\n}\n"
	psBroken    = "this is not javascript {{{"
	psReplaced  = "function response(flow) {\n  flow.response.headers.set(\"x-odda-proxy-script\", \"replaced\");\n}\n"
	psRaiser    = "function response(flow) {\n  throw new Error(\"ps-boom\");\n}\n"
	psInject    = "function request(flow) {\n  flow.request.headers.set(\"x-odda-injected\", \"upstream\");\n}\n"
	psEcho      = "function response(flow) {\n  var injected = flow.request.headers.get(\"x-odda-injected\");\n  flow.response.headers.set(\"x-odda-echo\", injected === undefined ? \"missing\" : injected);\n}\n"
	psRestore   = "function response(flow) {\n  flow.response.headers.set(\"x-odda-restored\", \"yes\");\n}\n"
)

func writeScript(t *testing.T, name, source string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProxyScriptInstallFilePersistsSource(t *testing.T) {
	t.Parallel()
	h := Start(t)
	r := asMap(h.Call("proxy_script_install", map[string]any{"name": "minimal", "file": writeScript(t, "ps_minimal.js", psMinimal)}))
	if r["name"] != "minimal" || asInt(r["size"]) <= 0 {
		t.Fatalf("install %v", r)
	}
	if _, err := os.Stat(scriptPath(h, "minimal")); err != nil {
		t.Fatalf("script.js: %v", err)
	}
}

func TestProxyScriptInstallSourceInline(t *testing.T) {
	t.Parallel()
	h := Start(t)
	r := asMap(h.Call("proxy_script_install", map[string]any{"name": "inline", "source": "function response(flow) {}"}))
	if r["name"] != "inline" || asInt(r["size"]) <= 0 {
		t.Fatalf("install %v", r)
	}
	if _, err := os.Stat(scriptPath(h, "inline")); err != nil {
		t.Fatalf("script.js: %v", err)
	}
}

func TestProxyScriptListReturnsInstalledSorted(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.Call("proxy_script_install", map[string]any{"name": "minimal", "file": writeScript(t, "ps_minimal.js", psMinimal)})
	h.Call("proxy_script_install", map[string]any{"name": "inline", "source": "function response(flow) {}"})
	var names []string
	for _, s := range asList(h.Call("proxy_script_list", map[string]any{})) {
		names = append(names, asStr(asMap(s)["name"]))
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "inline,minimal" {
		t.Fatalf("list %v", names)
	}
}

func TestProxyScriptRemoveDeletesScriptAndStopsHook(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	h.Call("proxy_script_install", map[string]any{"name": "addheader", "file": writeScript(t, "ps_addheader.js", psAddheader)})
	opener := proxyOpener(t, h.ProxyURL())

	hdrs := fetchHeaders(t, opener, fx.Base()+"/?marker=ps-fires")
	if hdrs["x-odda-proxy-script"] != "fired" {
		t.Fatalf("hook did not fire: %v", hdrs)
	}

	r := asMap(h.Call("proxy_script_remove", map[string]any{"name": "addheader"}))
	if r["name"] != "addheader" || r["removed"] != true {
		t.Fatalf("remove %v", r)
	}
	if _, err := os.Stat(filepath.Dir(scriptPath(h, "addheader"))); !os.IsNotExist(err) {
		t.Fatalf("slot dir still exists: %v", err)
	}

	hdrs = fetchHeaders(t, opener, fx.Base()+"/?marker=ps-stopped")
	if _, fired := hdrs["x-odda-proxy-script"]; fired {
		t.Fatalf("removed hook still fires: %v", hdrs)
	}

	h.WaitFlow("ps-fires")
}

func TestProxyScriptCollisionAndForceSwap(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	h.Call("proxy_script_install", map[string]any{"name": "minimal", "source": psMinimal})
	err := h.CallErr("proxy_script_install", map[string]any{"name": "minimal", "source": "function response(flow) {}"})
	if !strings.Contains(err, "already installed") {
		t.Fatalf("collision %q", err)
	}

	h.Call("proxy_script_install", map[string]any{"name": "addheader", "file": writeScript(t, "ps_addheader.js", psAddheader)})
	r := asMap(h.Call("proxy_script_install", map[string]any{"name": "addheader", "file": writeScript(t, "ps_replaced.js", psReplaced), "force": true}))
	if r["name"] != "addheader" {
		t.Fatalf("force install %v", r)
	}
	src, _ := os.ReadFile(scriptPath(h, "addheader"))
	if !strings.Contains(string(src), "replaced") {
		t.Fatalf("source not replaced: %q", src)
	}

	hdrs := fetchHeaders(t, proxyOpener(t, h.ProxyURL()), fx.Base()+"/?marker=ps-replaced")
	if hdrs["x-odda-proxy-script"] != "replaced" {
		t.Fatalf("replaced hook not live: %v", hdrs)
	}
}

func TestProxyScriptValidationErrorsVerbatim(t *testing.T) {
	t.Parallel()
	h := Start(t)
	minimal := writeScript(t, "ps_minimal.js", psMinimal)

	err := h.CallErr("proxy_script_install", map[string]any{"name": "both", "file": minimal, "source": "1"})
	if !strings.Contains(err, "Provide either file or source, not both") {
		t.Fatalf("both: %q", err)
	}
	err = h.CallErr("proxy_script_install", map[string]any{"name": "neither"})
	if !strings.Contains(err, "Provide file <path> or source <") {
		t.Fatalf("neither: %q", err)
	}
	h.CallErr("proxy_script_install", map[string]any{"name": "missing", "file": filepath.Join(t.TempDir(), "does-not-exist.js")})
	err = h.CallErr("proxy_script_install", map[string]any{"name": "empty", "source": "   "})
	if !strings.Contains(err, "source is empty") {
		t.Fatalf("empty: %q", err)
	}
	err = h.CallErr("proxy_script_remove", map[string]any{"name": "nope"})
	if !strings.Contains(err, "Proxy-script 'nope' not found") {
		t.Fatalf("remove: %q", err)
	}
}

func TestProxyScriptExecFailureErrors(t *testing.T) {
	t.Parallel()
	h := Start(t)
	err := h.CallErr("proxy_script_install", map[string]any{"name": "bad", "file": writeScript(t, "ps_bad.js", psBroken), "force": true})
	if !strings.Contains(err, "Failed to exec proxy-script 'bad'") {
		t.Fatalf("exec failure %q", err)
	}
}

func TestProxyScriptRuntimeHookErrorDoesNotCrashProxy(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	h.Call("proxy_script_install", map[string]any{"name": "raiser", "file": writeScript(t, "ps_raise.js", psRaiser)})
	proxy := h.ProxyURL()

	for _, marker := range []string{"ps-boom", "ps-after-boom"} {
		cp := e2efix.Curl(t, fx.Base()+"/?marker="+marker, proxy, "-o", "/dev/null", "-w", "curl_status=%{http_code}")
		if !strings.Contains(cp.Stdout, "curl_status=200") {
			t.Fatalf("curl %s: %q %q", marker, cp.Stdout, cp.Stderr)
		}
	}
	h.WaitFlow("ps-after-boom")
}

func TestProxyScriptCaptureHonestyFlowfileAhead(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	h.Call("proxy_script_install", map[string]any{"name": "injector", "file": writeScript(t, "ps_inject.js", psInject)})
	opener := proxyOpener(t, h.ProxyURL())
	fetchHeaders(t, opener, fx.Base()+"/?marker=ps-capture-honesty")

	rec := h.WaitFlow("ps-capture-honesty")
	req := flowFile(t, h, asStr(rec["id"]), "request")
	if strings.Contains(strings.ToLower(string(req)), "x-odda-injected") {
		t.Fatalf("captured request carries the hook's mutation: %q", req)
	}

	h.Call("proxy_script_install", map[string]any{"name": "echo", "file": writeScript(t, "ps_echo.js", psEcho)})
	hdrs := fetchHeaders(t, opener, fx.Base()+"/?marker=ps-echo")
	if hdrs["x-odda-echo"] != "upstream" {
		t.Fatalf("injector and echo scripts do not compose: %v", hdrs)
	}
}

func TestProxyScriptBootRestoreReaddsPersistedScript(t *testing.T) {
	t.Parallel()
	cfgHome := newConfigHome(t)
	dataDir := t.TempDir()
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	h, shutdown := startAt(t, dataDir, cfgHome)
	h.Call("proxy_script_install", map[string]any{"name": "restorer", "file": writeScript(t, "ps_restore.js", psRestore)})
	shutdown()

	h2, _ := startAt(t, dataDir, cfgHome)
	var names []string
	for _, s := range asList(h2.Call("proxy_script_list", map[string]any{})) {
		names = append(names, asStr(asMap(s)["name"]))
	}
	if !psHasName(names, "restorer") {
		t.Fatalf("restorer not listed after boot: %v", names)
	}

	hdrs := fetchHeaders(t, proxyOpener(t, h2.ProxyURL()), fx.Base()+"/?marker=ps-restored")
	if hdrs["x-odda-restored"] != "yes" {
		t.Fatalf("restored hook not live: %v", hdrs)
	}
}

func psHasName(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestProxyScriptBootWithBrokenScriptDoesNotKillSession(t *testing.T) {
	t.Parallel()
	cfgHome := newConfigHome(t)
	dataDir := t.TempDir()
	scriptDir := filepath.Join(dataDir, "proxy-scripts", "broken")
	if err := os.MkdirAll(scriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptDir, "script.js"), []byte(psBroken), 0o644); err != nil {
		t.Fatal(err)
	}
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	h, _ := startAt(t, dataDir, cfgHome)

	var names []string
	for _, s := range asList(h.Call("proxy_script_list", map[string]any{})) {
		names = append(names, asStr(asMap(s)["name"]))
	}
	if !psHasName(names, "broken") {
		t.Fatalf("broken slot not listed: %v", names)
	}

	hdrs := fetchHeaders(t, proxyOpener(t, h.ProxyURL()), fx.Base()+"/?marker=ps-broken-boot")
	if !strings.HasPrefix(hdrs["content-type"], "text/html") {
		t.Fatalf("proxy not serving after a broken boot slot: %v", hdrs)
	}
}
