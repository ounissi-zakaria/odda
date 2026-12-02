// See ADR-0018.
package proxyscript

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/exchange"
	"github.com/ounissi-zakaria/odda/internal/httpx"
)

const minimal = "function response(flow) {\n    pass\n}\n"

func newManager(t *testing.T) (*Manager, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	m := NewManager()
	m.SetLogger(log.New(logs, "", 0))
	return m, logs
}

func TestInstallPersistsSourceAndReportsSize(t *testing.T) {
	m, _ := newManager(t)
	dataDir := t.TempDir()
	src := "function response(flow) {}\n"
	r, err := m.Install(dataDir, "minimal", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if r["name"] != "minimal" || r["size"] != len(src) {
		t.Fatalf("install result %v", r)
	}
	if stored, err := os.ReadFile(filepath.Join(dataDir, "proxy-scripts", "minimal", "script.js")); err != nil || string(stored) != src {
		t.Fatalf("script.js = %q, %v", stored, err)
	}
	if !m.NameExists(dataDir, "minimal") || m.NameExists(dataDir, "other") {
		t.Fatal("NameExists mismatch")
	}
	r, err = m.Install(dataDir, "adder", "function response(flow) { flow.response.headers.set('x', 'y'); }\n", false)
	if err != nil || r["size"] != len("function response(flow) { flow.response.headers.set('x', 'y'); }\n") {
		t.Fatalf("install result %v %v", r, err)
	}
	list := m.List(dataDir)
	adder := "function response(flow) { flow.response.headers.set('x', 'y'); }\n"
	if len(list) != 2 || list[0]["name"] != "adder" || list[1]["name"] != "minimal" || list[0]["size"] != int64(len(adder)) {
		t.Fatalf("list %v", list)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "proxy-scripts", "notaslot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "proxy-scripts", "notaslot", "other.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(m.List(dataDir)) != 2 {
		t.Fatal("directories without script.js are not slots")
	}
	if got := m.List(t.TempDir()); got == nil || len(got) != 0 {
		t.Fatalf("List on an empty data dir = %v", got)
	}
}

func TestInstallCollisionAndForce(t *testing.T) {
	m, _ := newManager(t)
	dataDir := t.TempDir()
	if _, err := m.Install(dataDir, "s", minimal, false); err != nil {
		t.Fatal(err)
	}
	_, err := m.Install(dataDir, "s", minimal, false)
	if !errs.IsAnticipated(err) || err.Error() != "Proxy-script 's' already installed. Use force to overwrite." {
		t.Fatalf("collision = %v", err)
	}
	replaced := "function response(flow) { flow.response.headers.set('x-odda-proxy-script', 'replaced'); }\n"
	r, err := m.Install(dataDir, "s", replaced, true)
	if err != nil || r["name"] != "s" || r["size"] != len(replaced) {
		t.Fatalf("force install %v %v", r, err)
	}
	src, _ := os.ReadFile(ScriptPath(dataDir, "s"))
	if string(src) != replaced {
		t.Fatalf("force did not overwrite: %q", src)
	}
	ex := newExchange()
	if err := m.Response(ex); err != nil {
		t.Fatal(err)
	}
	if v, _ := ex.Response.Headers.Get("X-Odda-Proxy-Script"); v != "replaced" {
		t.Fatalf("old hook still live: %v", ex.Response.Headers)
	}
}

func TestInstallValidationMessages(t *testing.T) {
	m, logs := newManager(t)
	dataDir := t.TempDir()
	_, err := m.Install(dataDir, "empty", "   \n", true)
	if !errs.IsAnticipated(err) || err.Error() != "source is empty" {
		t.Fatalf("empty = %v", err)
	}
	_, err = m.Install(dataDir, "bad", "this is not javascript {{{", true)
	if !errs.IsAnticipated(err) || err.Error() != "Failed to exec proxy-script 'bad' (see server log)" {
		t.Fatalf("exec failure = %v", err)
	}
	if !strings.Contains(logs.String(), "Failed to exec proxy-script 'bad'") || !strings.Contains(logs.String(), "SyntaxError") {
		t.Fatalf("exec failure not logged: %s", logs.String())
	}
	if src, err := os.ReadFile(ScriptPath(dataDir, "bad")); err != nil || string(src) != "this is not javascript {{{" {
		t.Fatalf("source not persisted %q %v", src, err)
	}
	_, err = m.Install(dataDir, "throws", "throw new Error('at load')\n", false)
	if err == nil || err.Error() != "Failed to exec proxy-script 'throws' (see server log)" || !strings.Contains(logs.String(), "at load") {
		t.Fatalf("top-level throw = %v", err)
	}
}

func TestRemove(t *testing.T) {
	m, _ := newManager(t)
	dataDir := t.TempDir()
	_, _ = m.Install(dataDir, "s", minimal, false)
	r, err := m.Remove(dataDir, "s")
	if err != nil || r["name"] != "s" || r["removed"] != true {
		t.Fatalf("remove %v %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "proxy-scripts", "s")); !os.IsNotExist(err) {
		t.Fatal("slot directory still on disk")
	}
	_, err = m.Remove(dataDir, "s")
	if !errs.IsAnticipated(err) || err.Error() != "Proxy-script 's' not found" {
		t.Fatalf("remove twice = %v", err)
	}
	ex := newExchange()
	m.Response(ex)
	if ex.Response.Headers.Has("X-Removed") {
		t.Fatal("removed hook still live")
	}
}

func TestRestoreOnBootContainsBrokenSlots(t *testing.T) {
	m, logs := newManager(t)
	dataDir := t.TempDir()
	for name, src := range map[string]string{
		"alpha":  "function response(flow) { flow.response.headers.set('x-restored', 'alpha'); }\n",
		"broken": "this is not javascript {{{",
		"omega":  "function response(flow) { flow.response.headers.set('x-restored', 'omega'); }\n",
	} {
		if err := os.MkdirAll(filepath.Dir(ScriptPath(dataDir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ScriptPath(dataDir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "proxy-scripts", "noscript"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "proxy-scripts", "noscript", "README"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.RestoreOnBoot(dataDir)
	ex := newExchange()
	m.Response(ex)
	if v, _ := ex.Response.Headers.Get("X-Restored"); v != "omega" {
		t.Fatalf("restored hooks not live in name order: %v", ex.Response.Headers)
	}
	out := logs.String()
	for _, want := range []string{"Skipping proxy-script 'broken' on boot (exec failed; see preceding error)", "Restored proxy-script 'alpha'", "Restored proxy-script 'omega'"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %q: %s", want, out)
		}
	}
	if strings.Contains(out, "noscript") {
		t.Fatalf("non-slot dir mentioned: %s", out)
	}
	m.RestoreOnBoot(t.TempDir())
}

func newExchange() *exchange.Exchange {
	req := &httpx.Request{
		Method:  "POST",
		Version: "HTTP/1.1",
		Target:  "/p/a?x=1&y=2",
		Scheme:  "https",
		Host:    "example.test",
		Port:    443,
		Headers: httpx.Headers{{Name: "Host", Value: "example.test"}, {Name: "Cookie", Value: "a=1"}, {Name: "Cookie", Value: "b=2"}, {Name: "Content-Length", Value: "5"}},
		Body:    []byte("hello"),
	}
	resp := &httpx.Response{Version: "HTTP/2.0", StatusCode: 200, Reason: "OK", Headers: httpx.Headers{{Name: "content-type", Value: "text/plain"}, {Name: "set-cookie", Value: "a=1"}, {Name: "set-cookie", Value: "b=2"}}, Body: []byte("world")}
	bid := "abcde"
	return &exchange.Exchange{ID: 7, Request: req, Response: resp, BrowserID: &bid, Scheme: "https", Metadata: map[string]any{}, ClientAddr: "127.0.0.1:5000", ServerAddr: "10.0.0.1:443", StartTime: time.Now()}
}

func run(t *testing.T, script string, ex *exchange.Exchange, ws *exchange.WSMessage) (*Manager, string) {
	t.Helper()
	m, logs := newManager(t)
	if _, err := m.Install(t.TempDir(), "s", script, false); err != nil {
		t.Fatalf("install: %v\n%s", err, logs.String())
	}
	if ex.Response == nil {
		if err := m.Request(ex); err != nil {
			t.Fatal(err)
		}
	} else if err := m.Response(ex); err != nil {
		t.Fatal(err)
	}
	if ws != nil {
		if err := m.WSMessage(ex, *ws); err != nil {
			t.Fatal(err)
		}
	}
	return m, logs.String()
}

func str(t *testing.T, v any) string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("metadata value %T %v is not a string", v, v)
	}
	return s
}

func TestFlowRequestSurface(t *testing.T) {
	script := `
var fsapi = typeof fs.read;
function request(flow) {
  var u = flow.request.url;
  var h = flow.request.headers;
  flow.metadata.req = JSON.stringify([flow.request.method, flow.request.httpVersion, u.scheme, u.host, u.port, u.path, u.query, flow.request.text,
    flow.request.body instanceof Uint8Array, flow.request.body.length, flow.request.body[0], h.get("cookie"), h.getAll("COOKIE"), h.has("x-nope"), h.length, h.keys(), h.items(),
    flow.response, flow.error, flow.clientAddr, flow.serverAddr, flow.browserId, flow.websocket, fsapi]);
  h.set("cookie", "c=3");
  h.add("x-added", "1");
  h.remove("content-length");
  flow.metadata.after = JSON.stringify([h.get("Cookie"), h.getAll("cookie"), h.length]);
  flow.metadata.file = fs.read(fsPath);
  log.info("hello", 1, true);
  log.warn("w");
  log.error("e");
}
`
	tmp := t.TempDir()
	path := filepath.Join(tmp, "note.txt")
	os.WriteFile(path, []byte("file body"), 0o644)
	script = strings.ReplaceAll(script, "fsPath", "'"+path+"'")
	ex := newExchange()
	ex.Response = nil
	m, logs := run(t, script, ex, nil)
	_ = m
	got := str(t, ex.Metadata["req"])
	want := `["POST","HTTP/1.1","https","example.test",443,"/p/a",{"x":"1","y":"2"},"hello",true,5,104,"a=1",["a=1","b=2"],false,4,["Host","Cookie","Cookie","Content-Length"],[["Host","example.test"],["Cookie","a=1"],["Cookie","b=2"],["Content-Length","5"]],null,null,"127.0.0.1:5000","10.0.0.1:443","abcde",false,"function"]`
	if got != want {
		t.Fatalf("request surface:\n got %s\nwant %s", got, want)
	}
	if str(t, ex.Metadata["after"]) != `["c=3",["c=3"],3]` {
		t.Fatalf("header mutations %s", ex.Metadata["after"])
	}
	if str(t, ex.Metadata["file"]) != "file body" {
		t.Fatalf("fs.read = %q", ex.Metadata["file"])
	}
	for _, want := range []string{"INFO proxy-script 's': hello 1 true", "WARN proxy-script 's': w", "ERROR proxy-script 's': e"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("log lacks %q: %s", want, logs)
		}
	}
	added, _ := ex.Request.Headers.Get("X-Added")
	if ex.Request.Headers.Has("Content-Length") || added != "1" {
		t.Fatalf("headers not mutated: %v", ex.Request.Headers)
	}
}

func TestFlowResponseSurfaceAndMutation(t *testing.T) {
	script := `
function response(flow) {
  flow.metadata.before = JSON.stringify([flow.response.statusCode, flow.response.reason, flow.response.httpVersion, flow.response.headers.get("Set-Cookie"), flow.response.headers.getAll("set-cookie"), flow.response.text, flow.response.method, flow.response.url.host, flow.request.headers.get("x-seen")]);
  flow.response.statusCode = 403;
  flow.response.reason = "Nope";
  flow.response.headers.remove("set-cookie");
  flow.response.headers.add("set-cookie", "c=3");
  flow.response.text = flow.response.text + "!";
  flow.response.body = new Uint8Array([0xff, 0x00, 0x41]);
  flow.metadata.after = JSON.stringify([flow.response.headers.get("content-length"), flow.response.text.length > 0]);
}
`
	ex := newExchange()
	run(t, script, ex, nil)
	want := `[200,"OK","HTTP/2.0","a=1",["a=1","b=2"],"world","POST","example.test",null]`
	if got := str(t, ex.Metadata["before"]); got != want {
		t.Fatalf("response surface:\n got %s\nwant %s", got, want)
	}
	if ex.Response.StatusCode != 403 || ex.Response.Reason != "Nope" {
		t.Fatalf("status not mutated: %d %s", ex.Response.StatusCode, ex.Response.Reason)
	}
	if v := ex.Response.Headers.GetAll("Set-Cookie"); len(v) != 1 || v[0] != "c=3" {
		t.Fatalf("set-cookie not mutated: %v", v)
	}
	cl, _ := ex.Response.Headers.Get("Content-Length")
	if string(ex.Response.Body) != "\xff\x00A" || cl != "3" {
		t.Fatalf("body %x %v", ex.Response.Body, ex.Response.Headers)
	}
	if got := str(t, ex.Metadata["after"]); got != `["3",true]` {
		t.Fatalf("after %s", got)
	}
}

func TestFlowWebSocketHookSurface(t *testing.T) {
	script := `
function websocket_message(flow, message) {
  flow.metadata.ws = JSON.stringify([flow.websocket, flow.response.statusCode, message.from, message.type, message.isText, message.content instanceof Uint8Array, Array.from(message.content), message.text]);
}
`
	ex := newExchange()
	ex.WS = true
	ex.Response.StatusCode = 101
	ws := exchange.WSMessage{From: "client", Opcode: "binary", Content: "\x00\x63\u00ff"}
	run(t, script, ex, &ws)
	if got := str(t, ex.Metadata["ws"]); got != `[true,101,"client","binary",false,true,[0,99,255],null]` {
		t.Fatalf("ws surface %s", got)
	}
	ws = exchange.WSMessage{From: "server", Opcode: "text", Content: "héllo"}
	run(t, script, ex, &ws)
	if got := str(t, ex.Metadata["ws"]); got != `[true,101,"server","text",true,true,[104,195,169,108,108,111],"héllo"]` {
		t.Fatalf("ws text surface %s", got)
	}
	if ws.Content != "héllo" || ws.Opcode != "text" {
		t.Fatalf("hook must not alter the message: %+v", ws)
	}
}

func TestRespondFromHook(t *testing.T) {
	script := `
function request(flow) {
  if (flow.request.url.path == "/a") flow.respond();
  if (flow.request.url.path == "/b") flow.respond(201, [["x-one", "1"], ["x-two", "2"]], new Uint8Array([0xc3, 0xa9]));
  if (flow.request.url.path == "/c") flow.respond(204, {"x-three": "3"});
  if (flow.request.url.path == "/d") flow.error = flow.request.headers.get("x-reason");
}
`
	for _, tc := range []struct {
		path    string
		code    int
		body    string
		reason  string
		errText string
	}{
		{"/a", 200, "", "OK", ""},
		{"/b", 201, "é", "Created", ""},
		{"/c", 204, "", "No Content", ""},
		{"/d", 0, "", "", "because"},
	} {
		ex := newExchange()
		ex.Response = nil
		ex.Request.Target = tc.path
		ex.Request.Headers.Add("X-Reason", "because")
		run(t, script, ex, nil)
		if tc.errText != "" {
			if ex.Response != nil || ex.Err == nil || ex.Err.Error() != tc.errText {
				t.Fatalf("%s: response %v err %v", tc.path, ex.Response, ex.Err)
			}
			continue
		}
		if ex.Err != nil || ex.Response == nil || ex.Response.StatusCode != tc.code || ex.Response.Reason != tc.reason || string(ex.Response.Body) != tc.body {
			t.Fatalf("%s: %+v", tc.path, ex.Response)
		}
		h := ex.Response.Headers
		one, _ := h.Get("X-One")
		two, _ := h.Get("X-Two")
		three, _ := h.Get("X-Three")
		length, _ := h.Get("Content-Length")
		if length != strconv.Itoa(len(tc.body)) {
			t.Fatalf("%s: content-length %v", tc.path, h)
		}
		if tc.path == "/b" && (one != "1" || two != "2") {
			t.Fatalf("array headers %v", h)
		}
		if tc.path == "/c" && three != "3" {
			t.Fatalf("object headers %v", h)
		}
	}
}

func TestHookErrorsLeaveExchangeUnmodified(t *testing.T) {
	script := `
function request(flow) {
  flow.request.headers.set("x-partial", "yes");
  flow.request.text = "changed";
  flow.metadata.partial = true;
  flow.respond(200, {}, "half");
  throw new Error("ps-boom");
}
function response(flow) {
  flow.response.headers.set("x-partial", "yes");
  notDefinedAtAll(flow);
}
`
	ex := newExchange()
	ex.Response = nil
	_, logs := run(t, script, ex, nil)
	if ex.Response != nil || ex.Err != nil || ex.Request.Headers.Has("X-Partial") || string(ex.Request.Body) != "hello" || ex.Metadata["partial"] != nil {
		t.Fatalf("partial mutations survived the throw: %+v %q %v", ex.Response, ex.Request.Body, ex.Metadata)
	}
	if !strings.Contains(logs, "request hook failed") || !strings.Contains(logs, "ps-boom") {
		t.Fatalf("throw not logged: %s", logs)
	}
	ex2 := newExchange()
	_, logs = run(t, script, ex2, nil)
	if ex2.Response.Headers.Has("X-Partial") || !strings.Contains(logs, "response hook failed") || !strings.Contains(logs, "notDefinedAtAll") {
		t.Fatalf("response throw: %v %s", ex2.Response.Headers, logs)
	}
	bad := `
function request(flow) { flow.respond(99, {}, ""); }
function response(flow) { flow.request.url.port = 70000; }
`
	ex3 := newExchange()
	ex3.Response = nil
	_, logs = run(t, bad, ex3, nil)
	if ex3.Response != nil || !strings.Contains(logs, "between 100 and 599") {
		t.Fatalf("bad respond: %v %s", ex3.Response, logs)
	}
	ex4 := newExchange()
	_, logs = run(t, bad, ex4, nil)
	if ex4.Request.Port != 443 || !strings.Contains(logs, "between 0 and 65535") {
		t.Fatalf("bad port: %d %s", ex4.Request.Port, logs)
	}
}

func TestHookTimeoutIsFiveSeconds(t *testing.T) {
	script := `
function request(flow) { flow.request.headers.set("x-spin", "1"); while (true) {} }
function response(flow) { flow.response.headers.set("x-second", "works"); }
`
	ex := newExchange()
	ex.Response = nil
	start := time.Now()
	m, logs := run(t, script, ex, nil)
	elapsed := time.Since(start)
	if elapsed < 4*time.Second || elapsed > 8*time.Second {
		t.Fatalf("hook took %s", elapsed)
	}
	if ex.Request.Headers.Has("X-Spin") {
		t.Fatal("mutation before the timeout survived")
	}
	if !strings.Contains(logs, "request hook exceeded 5s") {
		t.Fatalf("timeout not logged: %s", logs)
	}
	ex2 := newExchange()
	if err := m.Response(ex2); err != nil {
		t.Fatal(err)
	}
	if !ex2.Response.Headers.Has("X-Second") {
		t.Fatal("runtime unusable after an interrupted hook")
	}
}

func TestHooksRunAcrossScriptsInNameOrderAndConcurrently(t *testing.T) {
	m, _ := newManager(t)
	dataDir := t.TempDir()
	_, _ = m.Install(dataDir, "zeta", "function response(flow) { flow.response.headers.add('x-order', 'zeta'); }\n", false)
	_, _ = m.Install(dataDir, "alpha", "function response(flow) { flow.response.headers.add('x-order', 'alpha'); }\n", false)
	ex := newExchange()
	if err := m.Response(ex); err != nil {
		t.Fatal(err)
	}
	if v := ex.Response.Headers.GetAll("X-Order"); len(v) != 2 || v[0] != "alpha" || v[1] != "zeta" {
		t.Fatalf("order %v", v)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e := newExchange()
			e.ID = int64(i)
			if err := m.Response(e); err != nil {
				t.Error(err)
			}
			if len(e.Response.Headers.GetAll("X-Order")) != 2 {
				t.Errorf("exchange %d: %v", i, e.Response.Headers)
			}
		}()
	}
	wg.Wait()
}

func TestChainWithoutHooksIsANoop(t *testing.T) {
	m, logs := newManager(t)
	_, _ = m.Install(t.TempDir(), "empty", "var x = 1;\n", false)
	ex := newExchange()
	before := string(ex.Response.Body)
	if m.Request(ex) != nil || m.Response(ex) != nil || m.WSMessage(ex, exchange.WSMessage{}) != nil || string(ex.Response.Body) != before || logs.Len() != 0 {
		t.Fatal("script without hooks changed something")
	}
}
