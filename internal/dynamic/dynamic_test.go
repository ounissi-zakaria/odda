package dynamic

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

const (
	uniName = "ünï\"x\\"
	uniExpr = "wîndow['a'].b"
	helper  = "if (!window.__usHelperRan__) window.__usHelperRan__ = 0;\nwindow.__usHelperRan__ += 1;\n"
)

func TestGenerateWrappersAndValidation(t *testing.T) {
	js, err := GenerateCallWrapper("jp", "JSON.parse")
	if err != nil {
		t.Fatal(err)
	}
	for _, placeholder := range []string{"$METADATA$", "$NAME_JSON$", "$OWNER_JSON$", "$PROP_JSON$"} {
		if strings.Contains(js, placeholder) {
			t.Fatalf("placeholder %s left unreplaced", placeholder)
		}
	}
	if !strings.Contains(js, `var __oddaOwnerExpr = "JSON";`) || !strings.Contains(js, `var __oddaProp = "parse";`) {
		t.Fatalf("unexpected call wrapper target split:\n%s", js)
	}
	if !strings.Contains(js, "Reflect.construct") {
		t.Fatalf("call wrapper must support constructors")
	}

	accJS, err := GenerateAccessWrapper("ih", "HTMLElement.prototype.innerHTML")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(accJS, `op: 'get'`) || !strings.Contains(accJS, `op: 'set'`) {
		t.Fatalf("access wrapper must record op")
	}

	bareAcc, err := GenerateAccessWrapper("pin", "myGlobal")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bareAcc, `var __oddaOwnerExpr = "";`) || !strings.Contains(bareAcc, `var __oddaProp = "myGlobal";`) {
		t.Fatalf("bare global access wrapper failed:\n%s", bareAcc)
	}

	for _, bad := range []string{"", "1 + 2", "foo..bar", "foo()"} {
		if _, err := GenerateCallWrapper("bad", bad); err == nil {
			t.Errorf("GenerateCallWrapper(%q) expected error", bad)
		}
		if _, err := GenerateAccessWrapper("bad", bad); err == nil {
			t.Errorf("GenerateAccessWrapper(%q) expected error", bad)
		}
	}
	if _, err := GenerateCallWrapper("  ", "JSON.parse"); err == nil {
		t.Error("empty wrap name must fail")
	}
}

func TestBuildConditionWithWhenAndStack(t *testing.T) {
	got := BuildCondition("lp-1", LogpointAddOptions{URL: "http://h/x.js", Line: 2, Col: 0, Expr: "greeting"})
	if !strings.Contains(got, `var v = (greeting);`) || strings.Contains(got, "__whenErr") || strings.Contains(got, "__oddaStack") {
		t.Fatalf("basic condition unexpected:\n%s", got)
	}
	cond := BuildCondition("lp-2", LogpointAddOptions{URL: "http://h/x.js", Line: 2, Col: 0, Expr: "({x, y})", When: "x > 5", IncludeStack: true})
	if !strings.Contains(cond, `if (!(x > 5)) return false;`) || !strings.Contains(cond, `window.__oddaStack`) {
		t.Fatalf("conditional/stack condition unexpected:\n%s", cond)
	}
}

func TestWrapsInstallListRemoveAndUserscriptIsolation(t *testing.T) {
	dataDir := t.TempDir()
	r, script, err := InstallCall(dataDir, "abcde", uniName, uniExpr)
	if err != nil {
		t.Fatal(err)
	}
	if r["name"] != uniName || r["type"] != "call" || r["expr"] != uniExpr || r["replaced"] != nil {
		t.Fatalf("InstallCall = %v", r)
	}
	if !strings.Contains(script, "// odda-wrap ") {
		t.Fatalf("script missing header: %s", script)
	}
	r2, _, err := InstallCall(dataDir, "abcde", uniName, uniExpr)
	if err != nil || r2["replaced"] != true {
		t.Fatalf("overwrite InstallCall = %v %v", r2, err)
	}
	if _, _, err := InstallAccess(dataDir, "abcde", "ih", "HTMLElement.prototype.innerHTML"); err != nil {
		t.Fatal(err)
	}
	wraps := ListWraps(dataDir, "abcde")
	if len(wraps) != 2 {
		t.Fatalf("ListWraps = %v", wraps)
	}
	if _, err := Install(dataDir, "abcde", "helper", helper); err != nil {
		t.Fatal(err)
	}
	userScripts := ListScripts(dataDir, "abcde")
	if len(userScripts) != 1 || userScripts[0]["name"] != "helper" {
		t.Fatalf("ListScripts must exclude internal wraps, got %v", userScripts)
	}
	removed, err := RemoveWrap(dataDir, "abcde", "ih")
	if err != nil || removed["name"] != "ih" || removed["removed"] != true {
		t.Fatalf("RemoveWrap = %v %v", removed, err)
	}
	if _, err := RemoveWrap(dataDir, "abcde", "nope"); err == nil || err.Error() != "Wrap 'nope' not found" {
		t.Fatalf("remove error = %v", err)
	}
	if got := ListWraps(t.TempDir(), "zzzzz"); got == nil || len(got) != 0 {
		t.Fatalf("ListWraps on missing dir = %v", got)
	}
}

func TestUserscriptsInstallListRemoveAndExtensionSync(t *testing.T) {
	dataDir := t.TempDir()
	r, err := Install(dataDir, "abcde", "helper", "x = 1\n")
	if err != nil || r["name"] != "helper" || r["size"] != 6 {
		t.Fatalf("Install = %v %v", r, err)
	}
	if _, err := Install(dataDir, "abcde", "ünï", "ää"); err != nil {
		t.Fatal(err)
	}
	scripts := ListScripts(dataDir, "abcde")
	if len(scripts) != 2 || scripts[1]["size"] != int64(4) || scripts[1]["name"] != "ünï" {
		t.Fatalf("size must count bytes on disk: %v", scripts)
	}
	content, err := os.ReadFile(filepath.Join(ExtensionDir(dataDir, "abcde"), contentFilename))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "default userscript: logpoint-helpers.js") || !strings.Contains(string(content), "userscript: helper") {
		t.Fatalf("content.js missing scripts: %s", content)
	}
	if _, err := Remove(dataDir, "abcde", "helper"); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(dataDir, "abcde", "helper"); err == nil || err.Error() != "Userscript 'helper' not found" {
		t.Fatalf("remove error = %v", err)
	}
	if got := ListScripts(dataDir, "nope"); got == nil || len(got) != 0 {
		t.Fatalf("ListScripts missing dir = %v", got)
	}
}

type fakeCDP struct {
	calls     []string
	resp      map[string]any
	responses map[string]map[string]any
	sources   map[string]string
	err       error
}

func (f *fakeCDP) Send(method string, params map[string]any) (map[string]any, error) {
	f.calls = append(f.calls, method)
	if f.err != nil {
		return nil, f.err
	}
	if method == "Debugger.getScriptSource" && f.sources != nil {
		sid, _ := params["scriptId"].(string)
		return map[string]any{"scriptSource": f.sources[sid]}, nil
	}
	if f.responses != nil {
		if r, ok := f.responses[method]; ok {
			return r, nil
		}
	}
	return f.resp, nil
}

func TestCoverageFilterKeyingSummaryAndLines(t *testing.T) {
	smap := map[string]ScriptInfo{
		"1": {ScriptID: "1", URL: "http://h/index.html", StartLine: 10, StartColumn: 4},
		"2": {ScriptID: "2", URL: "http://h/index.html", StartLine: 40, StartColumn: 2},
		"3": {ScriptID: "3", URL: "chrome-extension://abc/content.js"},
		"4": {ScriptID: "4", URL: ""},
		"5": {ScriptID: "5", URL: "http://h/app.js"},
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(`{"result": [
	  {"scriptId": "1", "url": "http://h/index.html", "functions": [
	     {"functionName": "", "ranges": [{"startOffset": 0, "endOffset": 12, "count": 1}]},
	     {"functionName": "", "ranges": [{"startOffset": 13, "endOffset": 25, "count": 0}]}]},
	  {"scriptId": "2", "url": "http://h/index.html", "functions": [
	     {"functionName": "onClick", "ranges": [{"startOffset": 0, "endOffset": 18, "count": 2}]}]},
	  {"scriptId": "3", "url": "chrome-extension://abc/content.js", "functions": [
	     {"functionName": "ext", "ranges": [{"startOffset": 0, "endOffset": 5, "count": 1}]}]},
	  {"scriptId": "4", "url": "", "functions": [
	     {"functionName": "pw", "ranges": [{"startOffset": 0, "endOffset": 5, "count": 1}]}]},
	  {"scriptId": "5", "url": "http://h/app.js", "functions": [
	     {"functionName": "run", "ranges": [{"startOffset": 0, "endOffset": 20, "count": 1}, {"startOffset": 10, "endOffset": 18, "count": 0}]}]}
	]}`), &raw); err != nil {
		t.Fatal(err)
	}
	acc := ParseCoverageDelta(raw, smap)

	defaultOut := acc.Format(nil, CoverageOptions{})
	scripts := defaultOut["scripts"].([]any)
	if len(scripts) != 3 {
		t.Fatalf("default coverage must exclude extension/empty URLs and keep distinct inline scripts, got %d: %v", len(scripts), scripts)
	}
	firstInline := scripts[0].(map[string]any)
	if fns := firstInline["functions"].([]any); len(fns) != 2 {
		t.Fatalf("anonymous functions must not collide: %v", fns)
	}

	withInternal := acc.Format(nil, CoverageOptions{IncludeInternal: true})
	if len(withInternal["scripts"].([]any)) != 5 {
		t.Fatalf("IncludeInternal must include all 5 scripts, got %d", len(withInternal["scripts"].([]any)))
	}

	cdp := &fakeCDP{sources: map[string]string{
		"5": "function run() {\n  return 42;\n}",
	}}
	filtered := acc.Format(cdp, CoverageOptions{URLFilter: "app.js", OnlyExecuted: true, WithLines: true})
	fScripts := filtered["scripts"].([]any)
	if len(fScripts) != 1 {
		t.Fatalf("url filter failed: %v", fScripts)
	}
	ranges := fScripts[0].(map[string]any)["functions"].([]any)[0].(map[string]any)["ranges"].([]any)
	if len(ranges) != 1 {
		t.Fatalf("only_executed must drop count=0 range: %v", ranges)
	}
	rg := ranges[0].(map[string]any)
	if rg["start_line"] != 0 || rg["start_col"] != 0 || rg["end_line"] != 1 || rg["snippet"] == "" {
		t.Fatalf("with_lines mapping unexpected: %v", rg)
	}

	sum := acc.Format(nil, CoverageOptions{URLFilter: "app.js", Summary: true})
	sumScript := sum["scripts"].([]any)[0].(map[string]any)
	if sumScript["functions_total"] != 1 || sumScript["functions_executed"] != 1 || sumScript["ranges_total"] != 2 || sumScript["ranges_executed"] != 1 {
		t.Fatalf("summary unexpected: %v", sumScript)
	}
}

type stopOnlyCDP struct{ calls []string }

func (f *stopOnlyCDP) Send(method string, params map[string]any) (map[string]any, error) {
	f.calls = append(f.calls, method)
	if method == "Profiler.stop" {
		return map[string]any{}, nil
	}
	return nil, errors.New("ignored")
}

func TestCoverageCDPSequence(t *testing.T) {
	cdp := &fakeCDP{}
	if err := Start(cdp); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Profiler.enable", "Profiler.start", "Profiler.startPreciseCoverage"}; !reflect.DeepEqual(cdp.calls, want) {
		t.Fatalf("Start calls = %v", cdp.calls)
	}
	failing := &fakeCDP{err: errors.New("boom")}
	if err := Start(failing); err == nil || len(failing.calls) != 1 {
		t.Fatalf("Start must stop at first failure: %v %v", err, failing.calls)
	}
	cdp = &fakeCDP{resp: map[string]any{"result": []any{}}}
	if delta, err := TakePreciseCoverage(cdp, map[string]ScriptInfo{}); err != nil || !reflect.DeepEqual(cdp.calls, []string{"Profiler.takePreciseCoverage"}) {
		t.Fatalf("TakePreciseCoverage: %v %v", err, cdp.calls)
	} else if scripts := delta.Format(nil, CoverageOptions{})["scripts"].([]any); len(scripts) != 0 {
		t.Fatalf("delta shape: %v", scripts)
	}
	tolerant := &stopOnlyCDP{}
	if err := Stop(tolerant); err != nil || !reflect.DeepEqual(tolerant.calls, []string{"Profiler.stopPreciseCoverage", "Profiler.stop", "Profiler.disable"}) {
		t.Fatalf("Stop calls = %v", tolerant.calls)
	}
}

func TestLogpointAddValidationResolvedAndSuggestions(t *testing.T) {
	smap := map[string]ScriptInfo{
		"9": {ScriptID: "9", URL: "http://h/bundle.min.js?v=123"},
	}
	cdp := &fakeCDP{resp: map[string]any{"breakpointId": "1:2:3"}}
	if _, err := Add(cdp, "lp-0", LogpointAddOptions{URL: "http://h/bundle.min.js?v=123", Expr: "a +"}, smap); err == nil {
		t.Fatal("invalid expr must fail at install time")
	}
	if _, err := Add(cdp, "lp-0", LogpointAddOptions{URL: "http://h/bundle.min.js?v=123", Expr: "x", When: "return 1"}, smap); err == nil {
		t.Fatal("invalid when must fail at install time")
	}
	r, err := Add(cdp, "lp-1", LogpointAddOptions{URL: "http://h/bundle.min.js", Line: 0, Col: 10, Expr: "x"}, smap)
	if err != nil {
		t.Fatal(err)
	}
	sugg, _ := r["suggestions"].([]string)
	if len(sugg) != 1 || sugg[0] != "http://h/bundle.min.js?v=123" {
		t.Fatalf("expected URL suggestion, got %v", r)
	}
	resolved := &fakeCDP{resp: map[string]any{
		"breakpointId": "1:0:12",
		"locations":    []any{map[string]any{"scriptId": "9", "lineNumber": float64(0), "columnNumber": float64(15)}},
	}}
	r, err = Add(resolved, "lp-2", LogpointAddOptions{URL: "http://h/bundle.min.js?v=123", Line: 0, Col: 10, Expr: "x", When: "x > 0", IncludeStack: true}, smap)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := r["warning"]; has {
		t.Fatalf("resolved location must silence warning: %v", r)
	}
	locs, _ := r["resolved_locations"].([]map[string]any)
	if len(locs) != 1 || locs[0]["col"] != 15 || locs[0]["url"] != "http://h/bundle.min.js?v=123" {
		t.Fatalf("resolved_locations = %v", r)
	}
}

func TestScriptsListAndSearch(t *testing.T) {
	smap := map[string]ScriptInfo{
		"1": {ScriptID: "1", URL: "http://h/bundle.min.js?v=1", StartLine: 0, StartColumn: 0, EndLine: 0, Length: 50},
		"2": {ScriptID: "2", URL: "http://h/", StartLine: 60, StartColumn: 4, EndLine: 65, Length: 40},
		"3": {ScriptID: "3", URL: "chrome-extension://ext/content.js"},
	}
	listed := ListLoadedScripts(smap, "", false)
	if len(listed) != 2 {
		t.Fatalf("ListLoadedScripts = %v", listed)
	}
	exactFilter := ListLoadedScripts(smap, "bundle.min.js?v=1", false)
	if len(exactFilter) != 1 || exactFilter[0]["url"] != "http://h/bundle.min.js?v=1" {
		t.Fatalf("literal query-string url_filter must match: %v", exactFilter)
	}
	cdp := &fakeCDP{sources: map[string]string{
		"1": `function s(){var u=n(c);t.tokens.push(u);}`,
		"2": "var a = 1;\n  window.EarlyBoot = atob('ok');",
	}}
	matches, err := SearchScripts(cdp, smap, ScriptSearchOptions{Query: "t.tokens.push", MaxMatches: 10})
	if err != nil || len(matches) != 1 {
		t.Fatalf("SearchScripts = %v %v", matches, err)
	}
	if matches[0]["line"] != 0 || matches[0]["col"] != 24 || matches[0]["url"] != "http://h/bundle.min.js?v=1" {
		t.Fatalf("match = %v", matches[0])
	}
	inlineMatches, err := SearchScripts(cdp, smap, ScriptSearchOptions{Query: "EarlyBoot", MaxMatches: 10})
	if err != nil || len(inlineMatches) != 1 || inlineMatches[0]["line"] != 61 || inlineMatches[0]["col"] != 9 {
		t.Fatalf("inline match = %v %v", inlineMatches, err)
	}
}

func TestHelpersSerializerAndConstructorsInNode(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	helpers, err := defaultScripts.ReadFile("default/logpoint-helpers.js")
	if err != nil {
		t.Fatal(err)
	}
	callWrap, err := GenerateCallWrapper("ctor", "MyClass")
	if err != nil {
		t.Fatal(err)
	}
	asyncWrap, err := GenerateCallWrapper("afn", "Obj.asyncFn")
	if err != nil {
		t.Fatal(err)
	}
	accWrap, err := GenerateAccessWrapper("gvar", "globalVal")
	if err != nil {
		t.Fatal(err)
	}
	harness := `
const assert = require('node:assert/strict');
const vm = require('node:vm');
const storageData = {};
const sandbox = {
  console, setTimeout, clearTimeout, Promise, Object, Array, Set, WeakMap, Reflect, Symbol, Error, TypeError, Uint8Array, ArrayBuffer, TextDecoder, Date, Math, JSON,
  sessionStorage: {
    getItem: (k) => (k in storageData ? storageData[k] : null),
    setItem: (k, v) => { storageData[k] = String(v); },
    removeItem: (k) => { delete storageData[k]; },
  },
  location: { origin: 'http://example.test', href: 'http://example.test/' },
};
sandbox.window = sandbox;
sandbox.self = sandbox;
sandbox.top = sandbox;
sandbox.globalThis = sandbox;
vm.createContext(sandbox);
vm.runInContext(process.env.HELPERS, sandbox);

(async () => {
  const s = sandbox.__oddaSerialize;
  const plain = (v) => JSON.parse(JSON.stringify(v));
  assert.deepEqual(plain(s(123n, 0, new Set())), { type: 'bigint', value: '123' });
  const errObj = plain(s(new TypeError('bad'), 0, new Set()));
  assert.equal(errObj.type, 'error');
  assert.equal(errObj.name, 'TypeError');
  assert.equal(errObj.message, 'bad');
  assert.deepEqual(plain(s(sandbox, 0, new Set())), { type: 'window', origin: 'http://example.test' });
  const buf = plain(s(new Uint8Array([0x68, 0x69]), 0, new Set()));
  assert.equal(buf.type, 'Uint8Array');
  assert.equal(buf.hex, '6869');
  assert.equal(buf.utf8, 'hi');
  const compact = plain(s({ fn: function big() { return 1; } }, 0, new Set(), { compactFunctions: true }));
  assert.deepEqual(compact.fn, { type: 'function', name: 'big' });
  const full = plain(s({ fn: function big() { return 1; } }, 0, new Set()));
  assert.ok(full.fn.source.includes('return 1'));

  vm.runInContext('window.MyClass = class MyClass { constructor(v) { this.v = v; } static tag() { return "ok"; } };', sandbox);
  vm.runInContext('window.Obj = { async asyncFn(x) { return x + 1; }, helper() { return 99; } };', sandbox);
  vm.runInContext('window.globalVal = "init";', sandbox);
  vm.runInContext(process.env.CALL_WRAP, sandbox);
  vm.runInContext(process.env.ASYNC_WRAP, sandbox);
  vm.runInContext(process.env.ACC_WRAP, sandbox);

  const inst = vm.runInContext('new window.MyClass(42n)', sandbox);
  assert.equal(inst.v, 42n);
  assert.equal(vm.runInContext('window.MyClass.tag()', sandbox), 'ok');
  const res = await vm.runInContext('Obj.asyncFn(5)', sandbox);
  assert.equal(res, 6);
  await new Promise((r) => setTimeout(r, 10));
  vm.runInContext('globalVal = "next"; globalVal;', sandbox);

  const ctorRec = plain(sandbox.__oddaWrap.find((r) => r.wrap === 'ctor'));
  assert.equal(ctorRec.constructed, true);
  assert.deepEqual(ctorRec.args[0], { type: 'bigint', value: '42' });

  const asyncRec = plain(sandbox.__oddaWrap.find((r) => r.wrap === 'afn'));
  assert.equal(asyncRec.ret.state, 'fulfilled');
  assert.equal(asyncRec.ret.value, 6);
  assert.equal(asyncRec.this.helper.source, undefined);

  const accRecs = plain(sandbox.__oddaWrap.filter((r) => r.wrap === 'gvar'));
  assert.equal(accRecs.some((r) => r.op === 'set' && r.args[0] === 'next'), true);
  assert.equal(accRecs.some((r) => r.op === 'get' && r.ret === 'next'), true);
  sandbox.__oddaFlushHist();
  const persisted = JSON.parse(storageData.__odda_hist_wrap);
  assert.ok(persisted.some((e) => e.data.wrap === 'afn' && e.data.ret.state === 'fulfilled'));
  assert.equal('origJSONParse' in sandbox, false);
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
`
	cmd := exec.Command(nodePath, "-e", harness)
	cmd.Env = append(os.Environ(),
		"HELPERS="+string(helpers),
		"CALL_WRAP="+callWrap,
		"ASYNC_WRAP="+asyncWrap,
		"ACC_WRAP="+accWrap,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node wrap/serializer test failed: %v\n%s", err, out)
	}
}

func TestRepr(t *testing.T) {
	cases := map[string]string{
		"accept":      "'accept'",
		"it's":        "\"it's\"",
		"a'b\"c":      "'a\\'b\"c'",
		"ünï":         "'ünï'",
		"\x00\x7f":    "'\\x00\\x7f'",
		"tab\there\n": "'tab\\there\\n'",
		"":            "''",
		"back\\slash": "'back\\\\slash'",
		"\u2028":      "'\\u2028'",
		"\U0001F600":  "'\U0001F600'",
	}
	for in, want := range cases {
		if got := pyjson.Repr(in); got != want {
			t.Errorf("pyjson.Repr(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestDisablePasskeysUserscript(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	script, err := defaultScripts.ReadFile("default/disable-passkeys.js")
	if err != nil {
		t.Fatal(err)
	}
	harness := `
const assert = require('node:assert/strict');
const vm = require('node:vm');
const src = process.env.SCRIPT;

function makeRealm({ withCaps = true, withCreds = true } = {}) {
  const calls = [];
  class CredentialsContainer {}
  CredentialsContainer.prototype.create = function (opts) {
    calls.push(['create', opts]);
    return Promise.resolve('native-create');
  };
  CredentialsContainer.prototype.get = function (opts) {
    calls.push(['get', opts]);
    return Promise.resolve('native-get');
  };
  function PublicKeyCredential() {}
  PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable = () => Promise.resolve(true);
  PublicKeyCredential.isConditionalMediationAvailable = () => Promise.resolve(true);
  if (withCaps) {
    PublicKeyCredential.getClientCapabilities = () => Promise.resolve({
      conditionalCreate: true,
      conditionalGet: true,
      hybridTransport: true,
      passkeyPlatformAuthenticator: true,
      userVerifyingPlatformAuthenticator: true,
      relatedOrigins: true,
    });
  }
  const sandbox = {
    DOMException,
    AbortController,
    Promise,
    Object,
    Symbol,
  };
  if (withCreds) {
    sandbox.PublicKeyCredential = PublicKeyCredential;
    sandbox.CredentialsContainer = CredentialsContainer;
    sandbox.navigator = { credentials: new CredentialsContainer() };
  }
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  return { sandbox, calls };
}

(async () => {
  const { sandbox, calls } = makeRealm();
  vm.runInContext(src, sandbox);
  vm.runInContext(src, sandbox);

  assert.equal(await sandbox.PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable(), false);
  assert.equal(await sandbox.PublicKeyCredential.isConditionalMediationAvailable(), false);
  const caps = await sandbox.PublicKeyCredential.getClientCapabilities();
  assert.deepEqual({ ...caps }, {
    conditionalCreate: false,
    conditionalGet: false,
    hybridTransport: false,
    passkeyPlatformAuthenticator: false,
    userVerifyingPlatformAuthenticator: false,
    relatedOrigins: true,
  });

  await assert.rejects(
    () => sandbox.navigator.credentials.create({ publicKey: { challenge: new Uint8Array(1) } }),
    (e) => e instanceof DOMException && e.name === 'NotAllowedError',
  );
  await assert.rejects(
    () => sandbox.navigator.credentials.get({ publicKey: { challenge: new Uint8Array(1) } }),
    (e) => e instanceof DOMException && e.name === 'NotAllowedError',
  );

  const preAborted = new AbortController();
  preAborted.abort('custom-abort');
  await assert.rejects(
    () => sandbox.navigator.credentials.get({ publicKey: {}, signal: preAborted.signal }),
    (e) => e === 'custom-abort',
  );

  const condCtrl = new AbortController();
  let condSettled = false;
  const condPromise = sandbox.navigator.credentials.get({
    publicKey: { challenge: new Uint8Array(1) },
    mediation: 'conditional',
    signal: condCtrl.signal,
  }).then(
    () => { condSettled = true; },
    (e) => { condSettled = true; throw e; },
  );
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(condSettled, false);
  condCtrl.abort();
  await assert.rejects(() => condPromise, (e) => e instanceof DOMException && e.name === 'AbortError');

  assert.equal(await sandbox.navigator.credentials.create({ password: { id: 'u' } }), 'native-create');
  assert.equal(await sandbox.navigator.credentials.get({ password: true }), 'native-get');
  assert.equal(await sandbox.navigator.credentials.get(), 'native-get');
  assert.equal(calls.length, 3);

  const noCaps = makeRealm({ withCaps: false });
  vm.runInContext(src, noCaps.sandbox);
  assert.equal(await noCaps.sandbox.PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable(), false);
  assert.equal(noCaps.sandbox.PublicKeyCredential.getClientCapabilities, undefined);

  const insecure = makeRealm({ withCreds: false });
  vm.runInContext(src, insecure.sandbox);
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
`
	cmd := exec.Command(nodePath, "-e", harness)
	cmd.Env = append(os.Environ(), "SCRIPT="+string(script))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("disable-passkeys.js test failed: %v\n%s", err, out)
	}
}
