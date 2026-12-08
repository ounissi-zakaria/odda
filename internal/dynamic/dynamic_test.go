package dynamic

import (
	"crypto/sha256"
	"encoding/hex"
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

func golden(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func canonical(t *testing.T, v any) string {
	t.Helper()
	if data, ok := v.([]byte); ok {
		v = string(data)
	}
	if s, ok := v.(string); ok {
		v = json.RawMessage(s)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("canonical JSON: %v", err)
	}
	b, err := pyjson.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertJSONEq(t *testing.T, name string, got any) {
	t.Helper()
	g, w := canonical(t, string(golden(t, name))), canonical(t, got)
	if g != w {
		t.Fatalf("%s:\n got  %s\n want %s", name, w, g)
	}
}

const (
	uniName = "ünï\"x\\"
	uniExpr = "wîndow['a'].b\n\t"
	helper  = "if (!window.__usHelperRan__) window.__usHelperRan__ = 0;\nwindow.__usHelperRan__ += 1;\n"
)

func TestGenerateWrappersMatchPython(t *testing.T) {
	cases := []struct {
		name, expr, call, access string
	}{
		{"jp", "JSON.parse", "wrap_call.js", ""},
		{"ih", "HTMLElement.prototype.innerHTML", "", "wrap_access.js"},
		{uniName, uniExpr, "wrap_call_unicode.js", "wrap_access_unicode.js"},
	}
	for _, c := range cases {
		if c.call != "" {
			if got := GenerateCallWrapper(c.name, c.expr); got != string(golden(t, c.call)) {
				t.Fatalf("call wrapper for %q differs from Python", c.name)
			}
		}
		if c.access != "" {
			if got := GenerateAccessWrapper(c.name, c.expr); got != string(golden(t, c.access)) {
				t.Fatalf("access wrapper for %q differs from Python", c.name)
			}
		}
	}
	for _, placeholder := range []string{"$METADATA$", "$NAME_JSON$", "$EXPR_JSON$", "$HELPERS$"} {
		if strings.Contains(GenerateCallWrapper("a", "b"), placeholder) {
			t.Fatalf("placeholder %s left unreplaced", placeholder)
		}
	}
}

func TestBuildConditionMatchesPython(t *testing.T) {
	if got := BuildCondition("lp-1", "http://h/x.js", 2, 0, "greeting"); got != string(golden(t, "logpoint_condition.js")) {
		t.Fatalf("condition differs:\n%s", got)
	}
	if got := BuildCondition("lp-2", "http://h/ünï.js", 0, 3, "a + \"x\""); got != string(golden(t, "logpoint_condition_unicode.js")) {
		t.Fatalf("unicode condition differs:\n%s", got)
	}
}

func TestWrapsInstallListRemove(t *testing.T) {
	dataDir := t.TempDir()
	r, err := InstallCall(dataDir, "abcde", uniName, uniExpr)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEq(t, "install_call_result.json", r)
	meta, err := os.ReadFile(wrapMetaPath(dataDir, "abcde", wrapUserscriptName(uniName)))
	if err != nil {
		t.Fatal(err)
	}
	if string(meta) != string(golden(t, "wrap_meta.json")) {
		t.Fatalf("wrap-meta.json:\n got  %s\n want %s", meta, golden(t, "wrap_meta.json"))
	}
	script, err := os.ReadFile(filepath.Join(UserscriptsDir(dataDir, "abcde"), wrapUserscriptName(uniName), ScriptFilename))
	if err != nil {
		t.Fatal(err)
	}
	if string(script) != string(golden(t, "wrap_call_unicode.js")) {
		t.Fatal("installed script.js is not the generated wrapper")
	}
	r, err = InstallAccess(dataDir, "abcde", "ih", "HTMLElement.prototype.innerHTML")
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEq(t, "install_access_result.json", r)
	assertJSONEq(t, "list_wraps.json", ListWraps(dataDir, "abcde"))
	if _, err := RemoveWrap(dataDir, "abcde", "ih"); err != nil {
		t.Fatal(err)
	}
	if got := ListWraps(dataDir, "abcde"); len(got) != 1 || got[0]["name"] != uniName {
		t.Fatalf("after remove: %v", got)
	}
	_, err = RemoveWrap(dataDir, "abcde", "nope")
	if err == nil || err.Error() != "Userscript '__odda-wrap__nope' not found" {
		t.Fatalf("remove error = %v", err)
	}
	other := t.TempDir()
	if _, err := InstallAccess(other, "abcde", "ih", "HTMLElement.prototype.innerHTML"); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveWrap(other, "abcde", "ih")
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEq(t, "wrap_remove.json", removed)
	if got := ListWraps(t.TempDir(), "zzzzz"); got == nil || len(got) != 0 {
		t.Fatalf("ListWraps on a missing dir must be an empty list, got %v", got)
	}
}

func TestUserscriptsInstallListRemoveAndExtensionSync(t *testing.T) {
	dataDir := t.TempDir()
	if _, err := Install(dataDir, "abcde", "helper", helper); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallCall(dataDir, "abcde", uniName, uniExpr); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallAccess(dataDir, "abcde", "ih", "HTMLElement.prototype.innerHTML"); err != nil {
		t.Fatal(err)
	}
	ext := ExtensionDir(dataDir, "abcde")
	content, err := os.ReadFile(filepath.Join(ext, contentFilename))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != string(golden(t, "content_with_scripts.js")) {
		t.Fatal("content.js differs from Python")
	}
	manifest, err := os.ReadFile(filepath.Join(ext, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(manifest) != string(golden(t, "manifest.json")) {
		t.Fatal("manifest.json differs from Python")
	}
	r, err := Install(dataDir, "abcde", "helper", "x = 1\n")
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEq(t, "userscript_install.json", r)
	assertJSONEq(t, "userscript_list.json", ListScripts(dataDir, "abcde"))
	if _, err := Install(dataDir, "abcde", "ünï", "ää"); err != nil {
		t.Fatal(err)
	}
	scripts := ListScripts(dataDir, "abcde")
	if len(scripts) != 4 || scripts[3]["size"] != int64(4) || scripts[3]["name"] != "ünï" {
		t.Fatalf("size must count bytes on disk: %v", scripts)
	}
	for name, src := range map[string]string{"b-script": "1", "a-script": "22", "Zed": "333", "_under": "4444"} {
		if _, err := Install(dataDir, "zzzzz", name, src); err != nil {
			t.Fatal(err)
		}
	}
	assertJSONEq(t, "userscript_list_sorted.json", ListScripts(dataDir, "zzzzz"))
	content, err = os.ReadFile(filepath.Join(ExtensionDir(dataDir, "zzzzz"), contentFilename))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != string(golden(t, "content_defaults_only.js")) {
		t.Fatal("defaults-only content.js differs from Python")
	}
	r, err = Remove(dataDir, "abcde", "helper")
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEq(t, "userscript_remove.json", r)
	_, err = Remove(dataDir, "abcde", "helper")
	if err == nil || err.Error() != "Userscript 'helper' not found" {
		t.Fatalf("remove error = %v", err)
	}
	if got := ListScripts(dataDir, "nope"); got == nil || len(got) != 0 {
		t.Fatalf("ListScripts on a missing dir must be an empty list, got %v", got)
	}
	extDir, err := SyncExtension(dataDir, "fresh")
	if err != nil || extDir != ExtensionDir(dataDir, "fresh") {
		t.Fatalf("SyncExtension = %q, %v", extDir, err)
	}
	if _, err := os.Stat(filepath.Join(extDir, "manifest.json")); err != nil {
		t.Fatal(err)
	}
}

type fakeCDP struct {
	calls []string
	resp  map[string]any
	err   error
}

func (f *fakeCDP) Send(method string, params map[string]any) (map[string]any, error) {
	f.calls = append(f.calls, method)
	return f.resp, f.err
}

var scriptMap = map[string]string{"2": "http://h/b.js", "3": ""}

func TestCoverageFormatMergeAndAccumulate(t *testing.T) {
	var raw any
	if err := json.Unmarshal([]byte(`{"result": [
	  {"scriptId": "1", "url": "http://h/a.js", "functions": [
	     {"functionName": "f", "ranges": [{"startOffset": 0, "endOffset": 10, "count": 1}, {"startOffset": 2, "endOffset": 5, "count": 0}]},
	     {"functionName": "", "ranges": [{"startOffset": 20, "endOffset": 30, "count": 3}]}]},
	  {"scriptId": "2", "url": "", "functions": [{"functionName": "g", "ranges": [{"startOffset": 0, "endOffset": 4, "count": 2}]}]},
	  {"scriptId": "3", "functions": [{"functionName": "h", "ranges": [{"startOffset": 1, "endOffset": 2, "count": 0}, {"startOffset": 1, "endOffset": 2, "count": 5}]}]}
	]}`), &raw); err != nil {
		t.Fatal(err)
	}
	delta := formatCoverage(raw.(map[string]any), scriptMap)
	assertJSONEq(t, "coverage_delta.json", delta)
	acc := NewAccumulator()
	assertJSONEq(t, "coverage_empty_acc.json", acc.FormatAccumulated())
	acc.MergeDelta(delta)
	var raw2 any
	if err := json.Unmarshal([]byte(`{"result": [{"scriptId": "1", "url": "http://h/a.js", "functions": [{"functionName": "f", "ranges": [{"startOffset": 0, "endOffset": 10, "count": 4}, {"startOffset": 7, "endOffset": 9, "count": 1}]}]}]}`), &raw2); err != nil {
		t.Fatal(err)
	}
	acc.MergeDelta(formatCoverage(raw2.(map[string]any), scriptMap))
	assertJSONEq(t, "coverage_accumulated.json", acc.FormatAccumulated())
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
		t.Fatalf("Start must stop at the first failure: %v %v", err, failing.calls)
	}
	cdp = &fakeCDP{resp: map[string]any{"result": []any{}}}
	if delta, err := TakePreciseCoverage(cdp, scriptMap); err != nil || !reflect.DeepEqual(cdp.calls, []string{"Profiler.takePreciseCoverage"}) {
		t.Fatalf("TakePreciseCoverage: %v %v", err, cdp.calls)
	} else if scripts, _ := delta["scripts"].([]any); len(scripts) != 0 {
		t.Fatalf("delta shape: %v", delta)
	}
	tolerant := &stopOnlyCDP{}
	if err := Stop(tolerant); err != nil || !reflect.DeepEqual(tolerant.calls, []string{"Profiler.stopPreciseCoverage", "Profiler.stop", "Profiler.disable"}) {
		t.Fatalf("Stop must tolerate stopPreciseCoverage/disable failures: %v %v", err, tolerant.calls)
	}
	failing = &fakeCDP{err: errors.New("no profiler")}
	if err := Stop(failing); err == nil || !reflect.DeepEqual(failing.calls, []string{"Profiler.stopPreciseCoverage", "Profiler.stop"}) {
		t.Fatalf("Stop must surface Profiler.stop failures: %v %v", err, failing.calls)
	}
}

func TestURLMatchesScriptMap(t *testing.T) {
	m := map[string]string{"1": "http://h/a.js", "2": "", "3": "http://h/x.js"}
	if URLMatchesScriptMap("", m) || URLMatchesScriptMap("b.js", m) {
		t.Fatal("no match expected")
	}
	if !URLMatchesScriptMap("http://h/a.js", m) || !URLMatchesScriptMap("x.js", m) || !URLMatchesScriptMap("h/x.js", m) {
		t.Fatal("match expected")
	}
}

func TestAddWarnsWhenNoScriptMatches(t *testing.T) {
	cdp := &fakeCDP{resp: map[string]any{"breakpointId": "1:2:3"}}
	r, err := Add(cdp, "lp-1", "x.js", 2, 0, "greeting", map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	want := "No loaded script matches url 'x.js'; the logpoint will not record until a script at that URL is loaded."
	if r["warning"] != want || r["cdp_id"] != "1:2:3" || r["status"] != "planted" {
		t.Fatalf("Add = %v", r)
	}
	if !reflect.DeepEqual(cdp.calls, []string{"Debugger.setBreakpointByUrl"}) {
		t.Fatalf("calls = %v", cdp.calls)
	}
	r, err = Add(cdp, "lp-2", "x.js", 2, 0, "greeting", map[string]string{"9": "http://h/x.js"})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := r["warning"]; has {
		t.Fatalf("no warning expected: %v", r)
	}
	resolved := &fakeCDP{resp: map[string]any{"breakpointId": "1:2:3", "locations": []any{map[string]any{"scriptId": "9"}}}}
	r, err = Add(resolved, "lp-3", "x.js", 2, 0, "greeting", map[string]string{"9": "http://h/x.js"})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := r["warning"]; has {
		t.Fatalf("a resolved location must silence the warning: %v", r)
	}
	unresolved := &fakeCDP{resp: map[string]any{"breakpointId": "1:2:3", "locations": []any{}}}
	r, err = Add(unresolved, "lp-4", "x.js", 2, 0, "greeting", map[string]string{"9": "http://h/x.js"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "No breakable code at line 2 col 0 in the loaded script at 'x.js'; the logpoint cannot record there."; r["warning"] != want {
		t.Fatalf("Add = %v", r)
	}
	removed, err := RemoveLogpoint(cdp, "1:2:3")
	if err != nil || removed["status"] != "removed" {
		t.Fatalf("RemoveLogpoint = %v, %v", removed, err)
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

func TestWrappersMatchPythonGolden(t *testing.T) {
	var want struct {
		CallSHA256   []string `json:"call_sha256"`
		AccessSHA256 []string `json:"access_sha256"`
		Cond         []string
		Repr         []string
	}
	if err := json.Unmarshal(golden(t, "wrap_golden.json"), &want); err != nil {
		t.Fatal(err)
	}
	digest := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	names := []string{"jp", "ünï\"x\\", "a'b", ""}
	exprs := []string{"JSON.parse", "wîndow['a'].b\n\t", "x$HELPERS$", ""}
	i := 0
	for _, n := range names {
		for _, e := range exprs {
			if got := digest(GenerateCallWrapper(n, e)); got != want.CallSHA256[i] {
				t.Fatalf("call wrapper differs from the Python spec for %q / %q", n, e)
			}
			if got := digest(GenerateAccessWrapper(n, e)); got != want.AccessSHA256[i] {
				t.Fatalf("access wrapper differs from the Python spec for %q / %q", n, e)
			}
			i++
		}
	}
	i = 0
	for _, u := range []string{"http://h/x.js", "http://h/ünï.js"} {
		for _, e := range exprs {
			if got := BuildCondition("lp-1", u, 2, 0, e); got != want.Cond[i] {
				t.Fatalf("condition differs from the Python spec for %q / %q", u, e)
			}
			i++
		}
	}
	reprInputs := []string{"accept", "it's", "a'b\"c", "ünï", "\x00\x7f", "tab\there\n", "", "back\\slash", "\u2028", "\U0001F600", "日本語", "\x85", "\u200b"}
	for k, in := range reprInputs {
		if got := pyjson.Repr(in); got != want.Repr[k] {
			t.Errorf("pyjson.Repr(%q) = %s, python %s", in, got, want.Repr[k])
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
