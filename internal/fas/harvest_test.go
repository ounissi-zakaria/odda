package fas

import (
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/ast"
)

func keyNames(keys []key) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k.name
	}
	return out
}

func TestWordsTokenizesBothSplits(t *testing.T) {
	got := Words([]byte("Payments API v2: user-id and payment_status!"))
	want := []string{"Payments", "API", "v2", "user-id", "and", "payment_status", "user", "id", "payment", "status"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Words = %v, want %v", got, want)
	}
}

func TestWordsHaveNoMinimumLength(t *testing.T) {
	got := Words([]byte("a bb ccc dd-ee"))
	want := []string{"a", "bb", "ccc", "dd-ee", "dd", "ee"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Words = %v, want %v", got, want)
	}
}

func TestWordsKeepDotsAndUnderscoresInFirstSplit(t *testing.T) {
	got := Words([]byte("  config.debug_mode,,x.y  "))
	want := []string{"config.debug_mode", "x.y", "config", "debug", "mode", "x", "y"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Words = %v, want %v", got, want)
	}
	if Words(nil) != nil || Words([]byte(" , ;")) != nil {
		t.Fatalf("empty input must yield no words: %v %v", Words(nil), Words([]byte(" , ;")))
	}
}

func TestWordsDropsPureDigitsAndOverlengthTokens(t *testing.T) {
	long := strings.Repeat("a", 33)
	got := Words([]byte("200 924 2026 " + long + " user.id ok123"))
	want := []string{"user.id", "ok123", "user", "id"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Words = %v, want %v", got, want)
	}
}

func TestHeadAndRequestWordsExcludeStatusLinesAndHeaderValues(t *testing.T) {
	head := []byte("HTTP/1.1 200 OK\r\nDate: Sun, 13 Dec 2026 12:52:40 GMT\r\nContent-Type: application/json\r\nCF-Ray: a6950c9c4abdf33f-BCN\r\nAccess-Control-Allow-Origin: https://accounts.northwestregisteredagent.com\r\nX-Custom-Thing: secretval\r\n\r\n")
	gotHead := headWords(head)
	for _, kept := range []string{"X-Custom-Thing", "Content-Type", "CF-Ray"} {
		if !contains(gotHead, kept) {
			t.Fatalf("headWords missing header name %q: %v", kept, gotHead)
		}
	}
	for _, dropped := range []string{"HTTP", "OK", "Sun", "Dec", "GMT", "application", "json", "a6950c9c4abdf33f-BCN", "secretval", "https"} {
		if contains(gotHead, dropped) {
			t.Fatalf("headWords must exclude status/value token %q: %v", dropped, gotHead)
		}
	}

	req := []byte("POST /api/items?limit=10 HTTP/1.1\r\nHost: h.example.com\r\nUser-Agent: Mozilla/5.0\r\nX-Debug-Mode: hiddenval\r\n\r\n{\"query\": \"bodytok\"}")
	gotReq := requestWords(req)
	for _, kept := range []string{"api", "items", "limit", "X-Debug-Mode", "query", "bodytok"} {
		if !contains(gotReq, kept) {
			t.Fatalf("requestWords missing %q: %v", kept, gotReq)
		}
	}
	for _, dropped := range []string{"POST", "HTTP", "Mozilla", "hiddenval", "h.example.com"} {
		if contains(gotReq, dropped) {
			t.Fatalf("requestWords must exclude method/version/header value %q: %v", dropped, gotReq)
		}
	}
}

func TestJSONKeysNestedParentChild(t *testing.T) {
	body := []byte(`{"user":{"name":"x","roles":["a"]},"pageSize":10,"users":[{"id":1}]}`)
	got := keyNames(bodyKeys("application/json", body))
	want := []string{"user", "user[name]", "user[roles]", "pageSize", "users", "users[id]"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("JSON keys = %v, want %v", got, want)
	}
}

func TestJSONKeysRecordFlagValues(t *testing.T) {
	body := []byte(`{"debug": true, "nested": {"trace": 0, "on": "false", "n": 1.5, "e": 1.0}, "count": 1, "nil": null, "arr": [false, {"x": "1"}]}`)
	got := bodyKeys("application/json; charset=utf-8", body)
	want := []key{
		{name: "debug", flag: "true"}, {name: "nested"}, {name: "nested[trace]", flag: "0"}, {name: "nested[on]", flag: "false"},
		{name: "nested[n]"}, {name: "nested[e]"}, {name: "count", flag: "1"}, {name: "nil"}, {name: "arr"}, {name: "arr[x]", flag: "1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %+v, want %+v", got, want)
	}
}

func TestJSONKeysMalformedBodyYieldsNothing(t *testing.T) {
	if got := jsonKeys([]byte(`{"a": 1, `)); got != nil {
		t.Fatalf("malformed JSON keys = %v", got)
	}
	if got := jsonKeys([]byte(`"just a string"`)); got != nil {
		t.Fatalf("root primitive keys = %v", got)
	}
}

func TestBodyKeysParsesJSONShapedPlainBodies(t *testing.T) {
	got := keyNames(bodyKeys("text/plain", []byte(` {"limit": 10, "q": {"deep": false}}`)))
	want := []string{"limit", "q", "q[deep]"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	if got := bodyKeys("text/plain", []byte(`hello {"a": 1}`)); got != nil {
		t.Fatalf("non-JSON plain body keys = %v", got)
	}
	if got := bodyKeys("text/html", []byte(`{"a": 1}`)); len(got) != 0 {
		t.Fatalf("HTML bodies never take the JSON path: %v", got)
	}
}

func TestHTMLFormAndHrefCandidates(t *testing.T) {
	body := []byte(`<html><body>
<form><input name="username"><textarea name="bio"></textarea>
<select name="country"></select><button name="go"></button></form>
<a href='/x?a=1&b=2'>link</a><a href='/y'>nolink</a>
</body></html>`)
	got := keyNames(bodyKeys("text/html", body))
	want := []string{"username", "bio", "country", "go", "a", "b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("HTML candidates = %v, want %v", got, want)
	}
}

func TestHTMLKeysFromScriptAndFlagValues(t *testing.T) {
	body := []byte(`<html><body>
<a href="/x?debug=true&page=2&keep=no">go</a>
<input name="verbose" value="false"><input name="q" value="hello"><input name="empty">
<select name="mode" value="true"></select>
<script src="/app.js"></script>
<script>var cfg = {"limit": 10, "offset": 0, "user_id": "u"}; init(cfg);</script>
<script type="application/json">{"bootstrap": true}</script>
</body></html>`)
	got := bodyKeys("text/html", body)
	want := []key{
		{name: "verbose", flag: "false"}, {name: "q"}, {name: "empty"}, {name: "mode"},
		{name: "debug", flag: "true"}, {name: "page"}, {name: "keep"},
		{name: "limit"}, {name: "offset"}, {name: "user_id"}, {name: "bootstrap"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("HTML keys = %+v, want %+v", got, want)
	}
}

func TestCandidatesFromRequest(t *testing.T) {
	request := []byte("POST /app?id=5&sort=asc HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"Content-Type: application/x-www-form-urlencoded\r\n" +
		"Cookie: session=abc; theme=dark\r\n" +
		"\r\n" +
		"name=alice&pw=x")
	got := keyNames(requestKeys(request))
	want := []string{"id", "sort", "name", "pw", "session", "theme"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request candidates = %v, want %v", got, want)
	}
	for _, k := range requestKeys(request) {
		if k.flag != "" {
			t.Fatalf("request keys never carry a flag: %+v", k)
		}
	}
}

func TestCandidatesFromRequestJSONBodyAddsNoFormKeys(t *testing.T) {
	request := []byte("POST /app HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"Content-Type: application/json\r\n" +
		"\r\n" +
		`{"amount": 5}`)
	got := keyNames(requestKeys(request))
	want := []string{"amount"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request candidates = %v, want %v", got, want)
	}
}

func TestIsTexty(t *testing.T) {
	for _, ct := range []string{
		"", "text/html", "application/json", "application/javascript", "text/xml",
		"application/xml", "application/xml; charset=utf-8", "application/xhtml+xml",
		"application/soap+xml", "application/x-www-form-urlencoded", "application/vnd.api+json",
	} {
		if !IsTexty(ct) {
			t.Fatalf("%q must be texty", ct)
		}
	}
	for _, ct := range []string{
		"image/png", "image/svg+xml", "application/octet-stream", "font/woff2", "video/mp4",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	} {
		if IsTexty(ct) {
			t.Fatalf("%q must not be texty", ct)
		}
	}
	if mediaType("Text/HTML; Charset=UTF-8") != "text/html" {
		t.Fatalf("mediaType = %q", mediaType("Text/HTML; Charset=UTF-8"))
	}
}

func TestLooksBinary(t *testing.T) {
	for _, sample := range [][]byte{
		[]byte("Cr24\x03\x00\x00\x00E\x04\x00\x00"),
		[]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"),
		[]byte("PK\x03\x04\x14\x00\x00\x00"),
		[]byte("\x01\x02\x03\x04\x05\x06\x07\x08hello"),
	} {
		if !looksBinary(sample) {
			t.Fatalf("looksBinary(%q) = false, want true", sample)
		}
	}
	for _, sample := range [][]byte{
		nil,
		[]byte(""),
		[]byte("<html><body>hello\t\r\n</body></html>"),
		[]byte("{\"title\": \"쿠팡 로켓배송 🚀 日本語 中文\"}"),
		append([]byte(strings.Repeat("a", binarySniffBytes)), 0),
	} {
		if looksBinary(sample) {
			t.Fatalf("looksBinary(%q) = true, want false", sample[:min(len(sample), 40)])
		}
	}
}

func TestRequestWordsSkipsBinaryBody(t *testing.T) {
	reqOctet := []byte("POST /upload?kind=apk HTTP/1.1\r\nHost: h.example.com\r\nContent-Type: application/octet-stream\r\n\r\nBinaryBodyToken")
	got := requestWords(reqOctet)
	if !contains(got, "upload") || !contains(got, "kind") || contains(got, "BinaryBodyToken") {
		t.Fatalf("octet-stream requestWords = %v", got)
	}
	reqNul := []byte("POST /upload?kind=bin HTTP/1.1\r\nHost: h.example.com\r\n\r\nCr24\x03\x00\x00\x00NulBodyToken")
	got = requestWords(reqNul)
	if !contains(got, "upload") || contains(got, "NulBodyToken") {
		t.Fatalf("binary-sniffed requestWords = %v", got)
	}
	if keys := bodyKeys("text/html", []byte("Cr24\x03\x00<input name=\"x\">")); keys != nil {
		t.Fatalf("binary bodyKeys = %v, want nil", keys)
	}
}

type seamStub struct {
	mu      sync.Mutex
	sources []string
}

var concatRe = regexp.MustCompile(`"(https?://[^"]*)"\s*\+\s*"([^"]*)"`)

func (s *seamStub) links(src []byte) []string {
	s.mu.Lock()
	s.sources = append(s.sources, string(src))
	s.mu.Unlock()
	var out []string
	for _, m := range concatRe.FindAllStringSubmatch(string(src), -1) {
		out = append(out, m[1]+m[2])
	}
	return out
}

func installSeam(t *testing.T) *seamStub {
	t.Helper()
	stub := &seamStub{}
	SetJSLinks(stub.links)
	t.Cleanup(func() { SetJSLinks(nil) })
	return stub
}

func TestLinksRegexPassOnJSONBody(t *testing.T) {
	body := []byte(`{"next":"/api/v2/users?page=2","cdn":"https://cdn.example.com/app.js",` +
		`"bad":"javascript:void(0)","contact":"mailto:x@y.z","phone":"tel:+1","blob":"data:text/plain,hi"}`)
	got := LinksFromBody("application/json", body)
	want := []string{"https://cdn.example.com/app.js", "/api/v2/users?page=2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %v, want %v", got, want)
	}
	if got := LinksFromBody("image/png", []byte("<a href=\"/nope\">x</a> https://cdn.example.com/app.js")); !reflect.DeepEqual(got, []string{"https://cdn.example.com/app.js", "/nope"}) {
		t.Fatalf("non-HTML bodies get the regex pass only: %v", got)
	}
}

func TestLinksHTMLAttributesAndInlineScript(t *testing.T) {
	stub := installSeam(t)
	body := []byte(`<html><body>
<a href="/x">go</a>
<script src="/app.js"></script>
<form action="/post"><input name="q"></form>
<a href="mailto:skip@me">m</a>
<a href="#top">top</a>
<script>fetch("https://api.example.com/v1/users?limit=10");</script>
<script>var x = 1;</script>
</body></html>`)
	got := LinksFromBody("text/html", body)
	want := []string{"/x", "/app.js", "/post", "https://api.example.com/v1/users?limit=10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %v, want %v", got, want)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.sources) != 2 || !strings.HasPrefix(stub.sources[0], "fetch(") || stub.sources[1] != "var x = 1;" {
		t.Fatalf("seam sources = %q", stub.sources)
	}
}

func TestInlineScriptsReachTheLinkSeamAsRawSpans(t *testing.T) {
	stub := installSeam(t)
	body := []byte(`<html><body>
<script src="/app.js"></script>
<script>fetch("https://api.example.com/v1/users?limit=10");</script>
<script type="text/javascript" data-x="1">var x = "a\nb";</script>
<script>var y = 1;
var z = 2;</script>
</body></html>`)
	LinksFromBody("text/html", body)
	var want []string
	for _, span := range ast.ScriptSpans(body) {
		want = append(want, string(body[span.Start:span.End]))
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(want) != 3 || !reflect.DeepEqual(stub.sources, want) {
		t.Fatalf("seam sources = %q, want the script spans %q", stub.sources, want)
	}
}

func TestLinksJSBodyGoesThroughSeam(t *testing.T) {
	stub := installSeam(t)
	js := []byte(`const base = "https://api.example.com";
fetch(base + "/v2/items?id=7");
fetch("https://api.example.com" + "/v3/items?id=9");
xhr.open("GET", "https://static.example.com/report.pdf");`)
	got := LinksFromBody("application/javascript; charset=utf-8", js)
	want := []string{"https://api.example.com/v3/items?id=9", "https://api.example.com", "https://static.example.com/report.pdf", "/v2/items?id=7", "/v3/items?id=9"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %v, want %v", got, want)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.sources) != 1 || stub.sources[0] != string(js) {
		t.Fatalf("seam must receive the whole JS body: %q", stub.sources)
	}
}

func TestLinksWithoutSeamUseAttributesAndRegexOnly(t *testing.T) {
	SetJSLinks(nil)
	body := []byte(`<a href="/x">go</a><script>fetch("https://api.example.com" + "/v1/users?limit=10");</script>`)
	got := LinksFromBody("text/html", body)
	want := []string{"/x", "https://api.example.com", "/v1/users?limit=10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %v, want %v", got, want)
	}
}

func TestLinksRegexTrimsPunctuationAndSkipsRoot(t *testing.T) {
	got := regexLinks([]byte(`See https://x.example.com/a?b=1), /root/path?x=1 and /. /`))
	want := []string{"https://x.example.com/a?b=1", "/root/path?x=1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("regex links = %v, want %v", got, want)
	}
}
