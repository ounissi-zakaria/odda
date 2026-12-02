package e2e

// See ADR-0052.

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"

	"github.com/ounissi-zakaria/odda/internal/scanner"
)

type corpusPattern struct{ src, flags string }

func (c corpusPattern) compile(t *testing.T) *scanner.Pattern {
	t.Helper()
	src := c.src
	if c.flags != "" {
		src = "(?" + c.flags + ")" + src
	}
	p, err := scanner.CompilePattern(src)
	if err != nil {
		t.Fatalf("compile %q flags %q: %v", c.src, c.flags, err)
	}
	return p
}

func compileCorpus(t *testing.T, corpus []corpusPattern) []*scanner.Pattern {
	t.Helper()
	out := make([]*scanner.Pattern, len(corpus))
	for i, c := range corpus {
		out[i] = c.compile(t)
	}
	return out
}

var exactCorpus = []corpusPattern{
	{`ab+c`, ""}, {`a(b|c)d`, ""}, {`a|ab`, ""}, {`ab|a`, ""}, {`foo|foobar`, ""}, {`foobar|foo`, ""},
	{`a+?b`, ""}, {`a{2,4}`, ""}, {`a{2}`, ""}, {`a{2,}`, ""}, {`(ab)+`, ""}, {`(?:ab)*c`, ""},
	{`(?:ab|ba)+x`, ""}, {`[ab]+`, ""}, {`[a-c]{3,}`, ""}, {`[^a]`, ""}, {`[^\d\s]`, ""}, {`\w+`, ""},
	{`\d+`, ""}, {`\s+`, ""}, {`\W+`, ""}, {`\S+`, ""}, {`\w+-\d+`, ""}, {`a+`, ""}, {`(?:foo)+`, ""},
	{`abab`, ""}, {`aa`, ""}, {`aba`, ""}, {`^ab`, ""}, {`ab$`, ""}, {`^ab$`, ""},
	{`^ab`, "m"}, {`ab$`, "m"}, {`^ab$`, "m"}, {`\Aab`, ""}, {`ab\Z`, ""}, {`^ab\Z`, ""},
	{`(?m)^err`, ""}, {`(?i)café`, ""}, {`café`, "i"}, {`(?i)K`, ""}, {`(?i:SET)-cookie`, ""},
	{`(?i)[a-z]+x`, ""}, {`x.y`, "s"}, {`(?s)x.y`, ""}, {`x.*y`, ""}, {`x.*?y`, ""}, {`日本`, ""},
	{`é{2}`, ""}, {`[éü]`, ""}, {`[^é]`, ""},
	{`Traceback \(most recent call last\):`, "m"}, {`^\s*at [\w$.]+\(\w+\.java:\d+\)`, "m"},
	{`\(node:internal/[\w/]+:\d+:\d+\)`, "m"}, {`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`, "m"},
	{`["']?client_?[Ss]ecret["']?\s*[:=]\s*["'][^"'\n]{8,}["']`, "m"},
	{`["']?api_?[Kk]ey["']?\s*[:=]\s*["'][^"'\n]{8,}["']`, "m"},
	{`Sorry, this shop is currently unavailable`, ""},
}

var craftedBodies = []string{
	"", "a", "ab", "abc", "aab", "abab", "abababab", "aaab", "banana", "xay xby",
	"ab\nab", "\nab", "ab\n", "abc\n\n", "a\nb\nab\n", "ab\ncd\nef", "abc\r\n",
	"err one\nno err\n err two\n", "Traceback (most recent call last):", "  at Foo.bar(File.java:42)",
	"(node:internal/util:1:2)", "-----BEGIN RSA PRIVATE KEY-----", `"client_secret": "supersecret123"`,
	`"api_key": "AKIAISHENANIGANS12"`, "<Code>NoSuchBucket</Code>...<BucketName>b</BucketName>",
	"Sorry, this shop is currently unavailable", "café CAFÉ Café cafe", "CAFÉ-AU-LAIT café",
	"日本語のテキスト japan", "éé ü 中五 éu", "K k K ſ ﬁ ss ß", "INITO İI ıi inito",
	"(?i:SET)-cookie literal", "  spaced\tout\n\r\n", "   ", "\n\n\n", "aaaa", "aabaa", "xxabxx",
	"foofoobar foobar foo", "word-42 word- 99 a-1", "énom-1 digénom",
}

var literalSplices = []string{
	"ab", "foo", "café", "É", "日本", "é{2}", "err", "Traceback", "secret", "client_secret",
	"BEGIN", "NoSuchBucket", "unavailable", "K", "İ", "ı", "word-9",
}

func corpusBodies() []string {
	bodies := append([]string(nil), craftedBodies...)
	pools := []string{"ab\n", "abc é中\n", "xyz üKſ\n", "aA \t\r\n", "foo é1\n日本x"}
	rng := rand.New(rand.NewPCG(20261106, 20261106))
	for range 240 {
		pool := pools[rng.IntN(len(pools))]
		var chunks []string
		for range rng.IntN(3) + 1 {
			chunk := make([]rune, rng.IntN(12))
			for i := range chunk {
				chunk[i] = []rune(pool)[rng.IntN(len([]rune(pool)))]
			}
			chunks = append(chunks, string(chunk))
		}
		if rng.Float64() < 0.6 {
			at := rng.IntN(len(chunks) + 1)
			chunks = append(chunks, "")
			copy(chunks[at+1:], chunks[at:])
			chunks[at] = literalSplices[rng.IntN(len(literalSplices))]
		}
		bodies = append(bodies, strings.Join(chunks, ""))
	}
	return bodies
}

func directEvidence(t *testing.T, pats []*scanner.Pattern, bodies []string) [][]any {
	t.Helper()
	out := make([][]any, len(bodies))
	for i, body := range bodies {
		for _, p := range pats {
			spans, err := p.FindAll(body)
			if err != nil {
				t.Fatalf("body %d %q: %v", i, body, err)
			}
			for _, span := range spans {
				out[i] = append(out[i], map[string]any{"where": "response_body", "offset": float64(span.Start), "detail": clipRunes(runeSpan(body, span.Start, span.End), 200)})
			}
		}
	}
	return out
}

func engineEvidence(t *testing.T, pats []*scanner.Pattern, bodies []string) [][]any {
	t.Helper()
	dataDir := t.TempDir()
	s := scanner.New(dataDir)
	if err := s.Register(&scanner.Rule{ID: "parity.corpus", Severity: scanner.Low, Title: "parity corpus", Compiled: scanner.CompiledPatterns{Body: pats}}); err != nil {
		t.Fatal(err)
	}
	for i, body := range bodies {
		s.Observe(storedFlow(t, dataDir, fmt.Sprintf("%05d", i), []byte(body), storedFlowOpts{}))
	}
	stop := startScanner(s)
	s.Flush()
	stop()
	byFlow := map[string][]any{}
	for _, rec := range findingsIndex(t, dataDir) {
		byFlow[asStr(rec["flow_id"])] = asList(rec["evidence"])
	}
	out := make([][]any, len(bodies))
	for i := range bodies {
		out[i] = byFlow[fmt.Sprintf("%05d", i)]
	}
	return out
}

func assertPathParity(t *testing.T, label string, pats []*scanner.Pattern, bodies []string) [][]any {
	t.Helper()
	got := engineEvidence(t, pats, bodies)
	want := directEvidence(t, pats, bodies)
	for i := range bodies {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("%s: body %d %q diverged between the engine path and the direct scan:\n engine=%v\n direct=%v", label, i, bodies[i], got[i], want[i])
		}
	}
	return got
}

func TestEngineCorpusSpansMatchDirectFindAll(t *testing.T) {
	pats := compileCorpus(t, exactCorpus)
	bodies := corpusBodies()
	got := assertPathParity(t, "exact corpus", pats, bodies)
	for i, body := range bodies {
		if len(got[i]) > 0 && len(body) == 0 {
			t.Fatalf("empty body produced evidence %v", got[i])
		}
	}
}

func TestCaseInsensitivePatternsRoundTrip(t *testing.T) {
	cases := []struct {
		src, flags, body string
	}{
		{`(?i)café`, "", "CAFÉ café Cafe CAFÉ"},
		{`(?i)secret`, "", "SeCrEt SECRET secret"},
		{`set-cookie:`, "i", "set-cookie: x=1\nSet-Cookie: y=2"},
		{`(?i)[a-z]+x`, "", "ABCX abcX İx ıx"},
		{`(?i)k`, "", "K k K ſ ﬁ"},
		{`(?i:CAFÉ)-au-lait`, "", "café-au-lait CAFÉ-AU-LAIT"},
	}
	pats := make([]*scanner.Pattern, len(cases))
	for i, c := range cases {
		pats[i] = corpusPattern{c.src, c.flags}.compile(t)
	}
	bodies := make([]string, len(cases))
	for i, c := range cases {
		bodies[i] = c.body
	}
	assertPathParity(t, "case-insensitive", pats, bodies)
}

func TestMultilineAnchorsRoundTrip(t *testing.T) {
	cases := []struct {
		src, flags string
		bodies     []string
	}{
		{`^ab`, "", []string{"ab", "\nab", "x\nab", "ab\nab"}},
		{`^ab`, "m", []string{"ab", "\nab", "x\nab", "ab\nab", "ab\nab\n"}},
		{`ab$`, "", []string{"ab", "ab\n", "ab\n\n", "ab\nab", "xab\n"}},
		{`ab$`, "m", []string{"ab", "ab\n", "ab\n\n", "ab\nab", "xab\n", "ab\r\n"}},
		{`^ab$`, "", []string{"ab", "ab\n", "\nab"}},
		{`^ab$`, "m", []string{"ab", "ab\n", "\nab", "ab\nab\n", "ab\nx\nab\n"}},
		{`(?m)^x`, "", []string{"x", "a\nx", "a\nx\nx", "\nx"}},
		{`\Aab`, "", []string{"ab", "ab\nab", "\nab"}},
		{`ab\Z`, "", []string{"ab", "ab\n", "ab\nab"}},
	}
	pats := make([]*scanner.Pattern, len(cases))
	bodies := map[string]int{}
	for i, c := range cases {
		pats[i] = corpusPattern{c.src, c.flags}.compile(t)
		for _, body := range c.bodies {
			bodies[body] = 0
		}
	}
	unique := make([]string, 0, len(bodies))
	for body := range bodies {
		unique = append(unique, body)
	}
	assertPathParity(t, "multiline anchors", pats, unique)
}

type refusedPattern struct {
	src, flags, hitBody string
}

var refusedCorpus = []refusedPattern{
	{`(?m)^# HELP ((?:prometheus|go|process)_\w+)[^\r\n]*\r?\n# TYPE \1 \w+`, "", "# HELP go_goroutines total\n# TYPE go_goroutines counter"},
	{`<script\b[^>]{0,120}\ssrc\s*=\s*[\"'][^\"']*(?<![\w-])polyfill\.io`, "", `<script defer src="https://polyfill.io/3.x"></script>`},
	{`\bAKIA[0-9A-Z]{16}\b`, "", "key=AKIA1234567890ABCDEF;"},
	{`a(?=b)`, "", "ab"},
	{`(?<=x)secret`, "", "xsecret"},
	{`(?<!x)secret`, "", "secret"},
	{`er++`, "", "error reader"},
	{`(?>ab)c`, "", "abc"},
	{`(?P<n>ab)(?P=n)`, "", "abab"},
	{`(?s)<Code>\s*NoSuchBucket\s*</Code>.{0,500}?<BucketName>[^<]{1,255}`, "m", "<Code>NoSuchBucket</Code>...<BucketName>b</BucketName>"},
	{`(?is)Telerik\.Web\.UI\.WebResource\.axd[^\"'>]{0,600}?Version(?:%3[dD]|=)`, "", "Telerik.Web.UI.WebResource.axdblahblahVersion=2013.1"},
	{`\b(?:api[_-]?key|secret|token|password)\s*[:=]\s*([\"'])[A-Za-z0-9+/=_.\-]{8,64}\1`, "", `config = dict(api_key = "sk_live_abcdefghijklmnop")`},
	{`(?is)<script(?=[^>]{0,200}\ssrc\s*=\s*[\"'])[^>]{0,400}>`, "", `<script defer src="https://good.example/x.js"></script>`},
	{`token(?![A-Za-z0-9_])`, "", "auth: token"},
}

func TestRefusedPatternsConfirmToDirectFindAllSpans(t *testing.T) {
	pats := make([]*scanner.Pattern, len(refusedCorpus))
	for i, c := range refusedCorpus {
		pats[i] = corpusPattern{c.src, c.flags}.compile(t)
	}
	rng := rand.New(rand.NewPCG(20261106, 20261106))
	for i, c := range refusedCorpus {
		if m, err := pats[i].Search(c.hitBody); err != nil || m == nil {
			t.Fatalf("corpus bug: %q must match its body (err %v)", c.src, err)
		}
		bodies := []string{c.hitBody, c.hitBody + " padding", "padding " + c.hitBody, c.hitBody + "\n" + c.hitBody, "no match here at all"}
		pool := "abc \n<script>\npolyfill.io\nAKIA\n0123 xsecret Help TYPE\n\"'= api_key sk_live token:\nVersion=\r\n"
		for range 60 {
			body := make([]byte, rng.IntN(80))
			for j := range body {
				body[j] = pool[rng.IntN(len(pool))]
			}
			bodies = append(bodies, string(body))
		}
		assertPathParity(t, fmt.Sprintf("refused %q", c.src), pats[i:i+1], bodies)
	}
}

func TestEmptyMatchPatternsScanIdenticallyToDirectFindAll(t *testing.T) {
	var pats []*scanner.Pattern
	for _, src := range []string{`a*`, `x?`, `(foo)*`, `a|`, ``} {
		pats = append(pats, corpusPattern{src, ""}.compile(t))
	}
	bodies := []string{"", "a", "banana", "foo foofoo", "xxx", "a\nb\n", "é中a"}
	assertPathParity(t, "empty-match shapes", pats, bodies)
}

func TestEmptyPatternSetScansNothing(t *testing.T) {
	dataDir := t.TempDir()
	s := scanner.New(dataDir)
	if err := s.Register(&scanner.Rule{ID: "parity.empty", Severity: scanner.Low, Title: "no matchers"}); err != nil {
		t.Fatal(err)
	}
	s.Observe(storedFlow(t, dataDir, "00001", []byte("anything"), storedFlowOpts{}))
	stop := startScanner(s)
	s.Flush()
	stop()
	if index := findingsIndex(t, dataDir); len(index) != 0 {
		t.Fatalf("findings %v", index)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "scanner")); err == nil {
		t.Fatal("scanner dir written without a finding")
	}
}

func TestMultichunkSizedBodiesSpansMatchDirectFindAll(t *testing.T) {
	// The oracle sized its bodies around the Python engine's GIL hand-off chunk
	// (256 KiB runes). The Go engine has no such chunk; its rune-offset table marks
	// every 4 KiB of bytes, so the same shapes are built over that stride, which
	// keeps every-position matches at an e2e-sized evidence volume.
	chunk := 1 << 12
	pats := compileCorpus(t, exactCorpus)
	bodies := []string{
		strings.Repeat(".", chunk-1) + "ab" + strings.Repeat(".", chunk+2),
		strings.Repeat(".", chunk-1) + "a" + "..." + "ab",
		strings.Repeat("ab"+strings.Repeat(".", chunk-2), 3),
		strings.Repeat("é.", chunk/2) + "ab" + strings.Repeat("é中", 8),
		strings.Repeat(".", 2*chunk+7),
		"ab" + strings.Repeat("日.", chunk/2) + "ab",
	}
	assertPathParity(t, "multichunk-sized bodies", pats, bodies)
}

func TestMultiPatternScanKeepsPatternsIndependent(t *testing.T) {
	pats := compileCorpus(t, []corpusPattern{{`one`, ""}, {`\btwo\b`, ""}, {`three|threex`, ""}, {`none`, ""}})
	got := engineEvidence(t, pats, []string{"one two threex one two"})
	want := [][]int{{0, 3}, {15, 18}, {4, 7}, {19, 22}, {8, 13}}
	var spans [][]int
	for _, e := range got[0] {
		ev := asMap(e)
		start := int(asFloat(ev["offset"]))
		spans = append(spans, []int{start, start + len([]rune(asStr(ev["detail"])))})
	}
	if !reflect.DeepEqual(spans, want) {
		t.Fatalf("spans %v want %v (one, two, three|threex, none)", spans, want)
	}
}

var t31PathPatterns = []struct{ name, src string }{
	{"literal", `Traceback \(most recent call last\):`},
	{"backreference", `(?m)^# HELP (\w+)[^\r\n]*\r?\n# TYPE \1 \w+`},
	{"lookbehind", `(?<=token=)[A-Za-z0-9]{8,}`},
	{"wide-bounded-repeat", `(?s)<Code>\s*NoSuchBucket\s*</Code>.{0,500}?<BucketName>[^<]{1,255}`},
}

var t31HitBody = "Traceback (most recent call last):\n" +
	"# HELP go_goroutines total\n# TYPE go_goroutines counter\n" +
	"?token=abc12345deadbeef\n" +
	"<Code>NoSuchBucket</Code>...<BucketName>b</BucketName>\n"

func t31RuleSource() string {
	var b strings.Builder
	b.WriteString("const PATHS = {\n")
	for _, p := range t31PathPatterns {
		b.WriteString("  " + strconv.Quote(p.name) + ": compile_pattern(" + strconv.Quote(p.src) + "),\n")
	}
	b.WriteString(`};
function directEvidence(text, pattern) {
  const out = [];
  for (const m of pattern.find_all(text)) {
    out.push({ where: "response_body", offset: m.index, detail: Array.from(m.text).slice(0, 200).join("") });
  }
  return out;
}
const RULES = [];
for (const name of Object.keys(PATHS)) {
  RULES.push({ id: "user.t31-decl-" + name, severity: Severity.LOW, title: name, body_patterns: [PATHS[name].source] });
  RULES.push({
    id: "user.t31-ref-" + name,
    severity: Severity.LOW,
    title: name,
    scan(view) {
      const body = view.body;
      if (body === null) return [];
      const evidence = directEvidence(body, PATHS[name]);
      if (evidence.length === 0) return [];
      return [{ rule_id: this.id, flow_id: String(view.record.id), severity: "low", title: this.title, evidence: evidence, refs: [] }];
    },
  });
}
RULES.push({
  id: "user.t31-gate-suppressed",
  severity: Severity.HIGH,
  title: "Literal gate suppressed a match",
  scan(view) {
    const body = view.body;
    if (body === null) return [];
    for (const name of Object.keys(PATHS)) {
      const p = PATHS[name];
      if (p.search(body) !== null && !passes_literal_gates(p, body)) {
        return [{ rule_id: this.id, flow_id: String(view.record.id), severity: "high", title: this.title,
                  evidence: [{ where: "response_body", offset: 0, detail: name }] }];
      }
    }
    return [];
  },
});
`)
	return b.String()
}

func settleScanner(h *Harness) {
	time.Sleep(100 * time.Millisecond)
	h.state.Scanner.Flush()
}

func TestFindingsIdenticalAcrossEnginePathsAndBehindLiteralGates(t *testing.T) {
	h := Start(t)
	h.Call("rule_install", map[string]any{"name": "t31-paths", "source": t31RuleSource()})
	proxy := h.ProxyURL()
	multibyte := strings.Repeat("é中", 50)
	crlf := strings.ReplaceAll(t31HitBody, "\n", "\r\n")
	fired := map[string]int{}
	for i, body := range []string{
		t31HitBody,
		"# HELP go_total\n# TYPE other counter\n<Code>NoSuchBucket</Code>\n(no bucket name)\ntoken=\nTraceback (most recent call last)\n",
		"plain ascii payload with nothing exotic in it\n",
		multibyte + t31HitBody,
		strings.Repeat("x", 300) + t31HitBody + " tail",
		t31HitBody + "\n" + t31HitBody,
		"a",
		crlf,
		"<Code>NoSuchBucket</Code>" + strings.Repeat(".", 400) + "<BucketName>dangling</BucketName>\n",
		"<Code>NoSuchBucket</Code>" + strings.Repeat(".", 600) + "<BucketName>too-far</BucketName>\n",
	} {
		fx := e2efix.FixtureSite(t, nil, body)
		marker := fmt.Sprintf("t31-body-%d", i)
		if got := scanCurlStatus(t, fx.Base()+"/?marker="+marker, proxy); got != "200" {
			t.Fatalf("curl %q", got)
		}
		flow := h.WaitFlow(marker)
		settleScanner(h)

		byRule := map[string][]map[string]any{}
		for _, f := range h.FindingsFor(asStr(flow["id"])) {
			byRule[asStr(f["rule_id"])] = append(byRule[asStr(f["rule_id"])], f)
		}
		for _, f := range byRule["user.t31-gate-suppressed"] {
			t.Errorf("body %d: literal gate suppressed a match of %q", i, findingEvidence(t, f, 0)["detail"])
		}
		for _, p := range t31PathPatterns {
			decl, ref := byRule["user.t31-decl-"+p.name], byRule["user.t31-ref-"+p.name]
			switch {
			case len(decl) > 1 || len(ref) > 1:
				t.Errorf("body %d %s: %d declarative and %d reference findings", i, p.name, len(decl), len(ref))
			case len(decl) == 1:
				fired[p.name]++
				if len(ref) == 0 || !reflect.DeepEqual(decl[0]["evidence"], ref[0]["evidence"]) {
					t.Errorf("body %d %s %q: engine path %v, direct find_all reference %v", i, p.name, body, decl[0]["evidence"], ref)
				}
			case len(ref) == 1:
				t.Errorf("body %d %s %q: direct find_all reference found %v, engine path found nothing", i, p.name, body, ref[0]["evidence"])
			}
		}
	}
	for _, p := range t31PathPatterns {
		if fired[p.name] == 0 {
			t.Errorf("%s: no body exercised a match", p.name)
		}
	}
}
