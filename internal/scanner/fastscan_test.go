package scanner

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

var parityCorpus = []string{
	`ab+c`, `a(b|c)d`, `a|ab`, `ab|a`, `foo|foobar`, `foobar|foo`, `a+?b`, `a{2,4}`, `a{2}`, `a{2,}`, `(ab)+`,
	`(?:ab)*c`, `(?:ab|ba)+x`, `[ab]+`, `[a-c]{3,}`, `[^a]`, `[^\d\s]`, `\w+`, `\d+`, `\s+`, `\W+`, `\S+`, `\w+-\d+`,
	`a+`, `(?:foo)+`, `abab`, `aa`, `aba`, `^ab`, `ab$`, `^ab$`, `(?m)^ab`, `(?m)ab$`, `(?m)^ab$`, `\Aab`, `ab\Z`, `^ab\Z`,
	`(?m)^err`, `(?i)café`, `café`, `(?i)K`, `(?i:SET)-cookie`, `(?i)[a-z]+x`, `(?s)x.y`, `x.*y`, `x.*?y`, `日本`, `é{2}`,
	`[éü]`, `[^é]`, `(?m)Traceback \(most recent call last\):`, `(?m)^\s*at [\w$.]+\(\w+\.java:\d+\)`,
	`\(node:internal/[\w/]+:\d+:\d+\)`, `-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`,
	`["']?client_?[Ss]ecret["']?\s*[:=]\s*["'][^"'\n]{8,}["']`, `Sorry, this shop is currently unavailable`,
	`\btwo\b`, `three|threex`, `one`, `none`, `x`, `a|`, `(foo)*`, `ab?c`, `abc{2}de`, `\x41bc`, `A(?#comment)BC`,
	`http://[a-z]+/`, `(?x) a b c`, `\Qa.b\E`, `[[:alpha:]]{3,}`, `(?i:café) x`, `\p{L}+foo`, `\0123`, `\u00e9{2}`,
}

var parityBodies = []string{
	"", "a", "ab", "abc", "aab", "abab", "abababab", "aaab", "banana", "xay xby", "ab\nab", "\nab", "ab\n", "abc\n\n",
	"a\nb\nab\n", "ab\ncd\nef", "abc\r\n", "err one\nno err\n err two\n", "Traceback (most recent call last):",
	"  at Foo.bar(File.java:42)", "(node:internal/util:1:2)", "-----BEGIN RSA PRIVATE KEY-----",
	`"client_secret": "supersecret123"`, `"api_key": "AKIAISHENANIGANS12"`,
	"<Code>NoSuchBucket</Code>...<BucketName>b</BucketName>", "Sorry, this shop is currently unavailable",
	"café CAFÉ Café cafe", "CAFÉ-AU-LAIT café", "日本語のテキスト japan", "éé ü 中五 éu", "K k K ſ ﬁ ss ß",
	"INITO İI ıi inito", "(?i:SET)-cookie literal", "  spaced\tout\n\r\n", "   ", "\n\n\n", "aaaa", "aabaa", "xxabxx",
	"foofoobar foobar foo", "word-42 word- 99 a-1", "énom-1 digénom", "ABC abc a.B", "http://example.com/,x", "abc ab c",
	"one two threex one two", "éé", "\x00", "ab{2}", "\n", "a\n", "€ab€", "a", "abcc", "abbcde", "abcde", "SET-cookie",
}

func parityBodiesGenerated() []string {
	rng := rand.New(rand.NewPCG(20261106, 1))
	bodies := append([]string(nil), parityBodies...)
	pools := [][]rune{[]rune("ab\n"), []rune("abc é中\n"), []rune("xyz üKſ\n"), []rune("aA \t\r\n"), []rune("foo é1\n日本x")}
	splices := []string{"ab", "foo", "café", "É", "日本", "é{2}", "err", "Traceback", "secret", "client_secret", "BEGIN", "K", "İ", "ı", "word-9", "a.b", "ABC"}
	for range 400 {
		pool := pools[rng.IntN(len(pools))]
		var chunks []string
		for range rng.IntN(3) + 1 {
			s := make([]rune, 0, 16)
			for range rng.IntN(12) {
				s = append(s, pool[rng.IntN(len(pool))])
			}
			chunks = append(chunks, string(s))
		}
		text := []rune(strings.Join(chunks, ""))
		if rng.Float64() < 0.6 {
			cut := rng.IntN(len(text) + 1)
			splice := []rune(splices[rng.IntN(len(splices))])
			text = append(append(append([]rune{}, text[:cut]...), splice...), text[cut:]...)
		}
		bodies = append(bodies, string(text))
	}
	return bodies
}

func retirePatterns(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "tests", "e2e", "fixtures", "rules", "retirejs", "jsrepository.json"))
	if err != nil {
		t.Fatalf("retirejs dataset: %v", err)
	}
	var doc map[string]struct {
		Extractors struct {
			Filecontent []string `json:"filecontent"`
			Filename    []string `json:"filename"`
		} `json:"extractors"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, entry := range doc {
		for _, p := range entry.Extractors.Filecontent {
			out = append(out, strings.ReplaceAll(p, "§§version§§", `(?P<version>[0-9][0-9.a-z_\-]+)`))
		}
		for _, p := range entry.Extractors.Filename {
			out = append(out, strings.ReplaceAll(p, "§§version§§", `(?P<version>[0-9][0-9.a-z_\-]+)`))
		}
	}
	return out
}

func compileAll(t *testing.T, sources []string) []*Pattern {
	t.Helper()
	var out []*Pattern
	for _, src := range sources {
		p, err := CompilePattern(src)
		if err != nil {
			t.Fatalf("compile %q: %v", src, err)
		}
		out = append(out, p)
	}
	return out
}

var refusedCorpus = []string{
	`(?m)^# HELP ((?:prometheus|go|process)_\w+)[^\r\n]*\r?\n# TYPE \1 \w+`,
	`<script\b[^>]{0,120}\ssrc\s*=\s*["'][^"']*(?<![\w-])polyfill\.io`,
	`a(?=b)`, `(?<=x)secret`, `(?<!x)secret`, `er++`, `(?>ab)c`, `(?P<n>ab)(?P=n)`,
	`(?s)<Code>\s*NoSuchBucket\s*</Code>.{0,500}?<BucketName>[^<]{1,255}`, `rev=([0-9.]+) echo:\1`,
	`[^\n]{0,8000}END`,
	`(?i)<script\b[^>]{0,300}\ssrc\s*=\s*["'][^"']*(?<![\w-])(?:polyfill\.io|bootcdn\.net)(?![\w.-])[^"']*["']`,
	`\b(?:api[_-]?key|secret|token|password)\s*[:=]\s*(["'])[A-Za-z0-9+/=_.\-]{4,32}\1`,
}

func TestFastScanSpansMatchDirectEngine(t *testing.T) {
	sources := append(append([]string(nil), parityCorpus...), retirePatterns(t)...)
	sources = append(sources, refusedCorpus...)
	pats := compileAll(t, sources)
	fs := newFastScan(pats)
	for _, body := range parityBodiesGenerated() {
		spans, err := fs.findAll(body)
		if err != nil {
			t.Fatalf("findAll(%q): %v", body, err)
		}
		off := newOffsets(body)
		for i, p := range pats {
			want, err := p.FindAll(body)
			if err != nil {
				t.Fatalf("direct %q: %v", p.Source, err)
			}
			got := spansToRunes(spans[i], off)
			if len(got) != len(want) {
				t.Fatalf("pattern %q diverged on body %q: engine=%v direct=%v", p.Source, body, got, want)
			}
			for k := range want {
				if got[k] != want[k] {
					t.Fatalf("pattern %q diverged on body %q: engine=%v direct=%v", p.Source, body, got, want)
				}
			}
		}
	}
}

func TestFastScanLargeBodiesMatchDirectEngine(t *testing.T) {
	pats := compileAll(t, parityCorpus)
	fs := newFastScan(pats)
	chunk := 1 << 14
	bodies := []string{
		strings.Repeat(".", chunk-1) + "ab" + strings.Repeat(".", chunk+2),
		strings.Repeat(".", chunk-1) + "a..." + "ab",
		strings.Repeat("ab"+strings.Repeat(".", chunk-2), 3),
		strings.Repeat("é.", chunk/2) + "ab" + strings.Repeat("é中", 8),
		strings.Repeat(".", 2*chunk+7),
		"ab" + strings.Repeat("日.", chunk/2) + "ab",
	}
	for _, body := range bodies {
		spans, err := fs.findAll(body)
		if err != nil {
			t.Fatal(err)
		}
		off := newOffsets(body)
		for i, p := range pats {
			want, _ := p.FindAll(body)
			got := spansToRunes(spans[i], off)
			if len(got) != len(want) {
				t.Fatalf("pattern %q diverged on len=%d: %d vs %d spans", p.Source, len(body), len(got), len(want))
			}
			for k := range want {
				if got[k] != want[k] {
					t.Fatalf("pattern %q diverged on len=%d: engine=%v direct=%v", p.Source, len(body), got[:min(4, len(got))], want[:min(4, len(want))])
				}
			}
		}
	}
}

func TestFastScanEmptySetAndUngated(t *testing.T) {
	fs := newFastScan(nil)
	if spans, err := fs.findAll("anything"); err != nil || len(spans) != 0 {
		t.Fatalf("spans=%v err=%v", spans, err)
	}
	pats := compileAll(t, []string{`one`, `\btwo\b`, `three|threex`, `none`, `x`, `\w+-\d+`})
	fs = newFastScan(pats)
	spans, err := fs.findAll("one two threex one two word-5")
	if err != nil {
		t.Fatal(err)
	}
	off := newOffsets("one two threex one two word-5")
	expect := [][]Span{{{0, 3}, {15, 18}}, {{4, 7}, {19, 22}}, {{8, 13}}, nil, {{13, 14}}, {{23, 29}}}
	for i := range pats {
		got := spansToRunes(spans[i], off)
		if len(got) != len(expect[i]) {
			t.Fatalf("pattern %q: got %v want %v", pats[i].Source, got, expect[i])
		}
		for k := range got {
			if got[k] != expect[i][k] {
				t.Fatalf("pattern %q: got %v want %v", pats[i].Source, got, expect[i])
			}
		}
	}
}

func TestFastScanInternalLiteralAnchorsAvoidFullScans(t *testing.T) {
	sources := []string{
		`[0-9a-f]{32}-us[0-9]{1,2}\b`,
		`\d{8,10}:AA[a-zA-Z0-9_-]{32,33}\b`,
		`[a-z0-9]{14}\.atlasv1\.[a-z0-9\-_=]{60,70}\b`,
		`d[oa]p_v1_[a-f0-9]{64}\b`,
		`gh[ousr]_[A-Za-z0-9]{36}\b`,
		`foo-[a-z]{2}-bar|baz-[0-9]{2}-qux`,
		`a{0,3}aba`,
		`(ab)+cd`,
		`(?i)secret-[a-z]+`,
		`(?i)[0-9]{4}-secret-[a-z]+`,
	}
	pats := compileAll(t, sources)
	fs := newFastScan(pats)
	full := make([]bool, len(pats))
	scanHook = func(p *Pattern, isFull bool) {
		for i, candidate := range pats {
			if candidate == p {
				full[i] = isFull
			}
		}
	}
	defer func() { scanHook = nil }()
	body := "0123456789abcdef0123456789abcdef-us12 " +
		"12345678:AAabcdefghijklmnopqrstuvwxyzABCDEF " +
		"abcdefghijklmn.atlasv1." + strings.Repeat("a", 60) + " " +
		"dop_v1_" + strings.Repeat("a", 64) + " " +
		"ghp_" + strings.Repeat("a", 36) + " " +
		`foo-zz-bar baz-42-qux ababa ababcd SECRET-value 1234-SECRET-value`
	spans, err := fs.findAll(body)
	if err != nil {
		t.Fatal(err)
	}
	off := newOffsets(body)
	for i, p := range pats {
		want, err := p.FindAll(body)
		if err != nil {
			t.Fatalf("direct %q: %v", p.Source, err)
		}
		got := spansToRunes(spans[i], off)
		if len(got) != len(want) {
			t.Fatalf("pattern %q: got %v want %v", p.Source, got, want)
		}
		for k := range want {
			if got[k] != want[k] {
				t.Fatalf("pattern %q: got %v want %v", p.Source, got, want)
			}
		}
		if full[i] {
			t.Errorf("pattern %q used a full-body scan", p.Source)
		}
	}
}

var slotSources = []string{
	`(?i:^set-cookie:\s*xdebug_session=)`, `(?i:^xdebug_session_start$)`,
	`(?m)Traceback \(most recent call last\):`, `(?m)^\s*at [\w$.]+\(\w+\.java:\d+\)`, `(?m)^Fatal error: Uncaught`,
	`(?m)^#\d+ /\S+\(\d+\):`, `\(node:internal/[\w/]+:\d+:\d+\)`, `(?m)^\s*at (?:System|Microsoft)\.[\w.]+\(`,
	`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`,
	`["']?client_?[Ss]ecret["']?\s*[:=]\s*["'][^"'\n]{8,}["']`, `["']?api_?[Kk]ey["']?\s*[:=]\s*["'][^"'\n]{8,}["']`,
	`["']?refresh_?[Tt]oken["']?\s*[:=]\s*["'][^"'\n]{8,}["']`, `(?:console\.log|logger?\.\w+)\([^)\n]*password[^\n)]*`,
	`\bAKIA[0-9A-Z]{16}\b`,
	`(?i)^set-cookie:[^\r\n]*\brememberMe=deleteMe\b`,
	`(?is)Telerik\.Web\.UI\.WebResource\.axd[^"'>]{0,600}?Version(?:%3[dD]|=)(?:(?:200[7-9]|201[0-6])\.\d{1,3}\.\d{2,4}|2017\.1\.\d{3}|2017\.2\.503)(?:\.\d{2,4})?`,
	`(?m)^# HELP ((?:prometheus|go|process)_[a-zA-Z0-9_:]+)[^\r\n]*\r?\n# TYPE \1 (?:counter|gauge|histogram|summary)\b`,
	`(?i)^(?:sess\w*|phpsessid|jsessionid|asp\.net_sessionid|token|access_token|auth_token|authtoken|id_token|auth)$`,
	`(?i)^(?:pass|pwd|passwd|password\w*)$`, `(?i)^authorization:`,
	`(?i)<script\b[^>]{0,300}\ssrc\s*=\s*["'][^"']*(?<![\w-])(?:polyfill\.io|bootcdn\.net|bootcss\.com|staticfile\.org|staticfile\.net|uncdn\.com)(?![\w.-])[^"']*["']`,
	`(?s)<Code>\s*NoSuchBucket\s*</Code>.{0,500}?<BucketName>[^<]{1,255}`, `Sorry, this shop is currently unavailable`,
}

func TestGatesNeverSuppressAMatch(t *testing.T) {
	sources := append(append(append([]string(nil), parityCorpus...), retirePatterns(t)...), slotSources...)
	sources = append(sources, refusedCorpus...)
	gated := 0
	for _, src := range sources {
		p, err := CompilePattern(src)
		if err != nil {
			t.Fatalf("compile %q: %v", src, err)
		}
		if p.gates != nil {
			gated++
		}
	}
	if gated < len(sources)*3/4 {
		t.Fatalf("gate coverage collapsed: %d/%d", gated, len(sources))
	}
	rng := rand.New(rand.NewPCG(20261007, 1))
	alphabet := []rune("ab(){}[]<>=:./*_- \n\"'0159azAZAPIkeyhttpsrcİıſKẞß")
	texts := []string{
		`x mustache.version = "2.5.0"`, "/*! jQuery v3.1.1 */", "/* PDFObject v2.1.1 */",
		"Traceback (most recent call last): boom", "AKIAIOSFODNN7EXAMPLE", `api_key = "sk_live_abcdefghijklmnop"`,
		"https://cdn.polyfill.io/v3/polyfill.min.js", "<Error><Code>NoSuchBucket</Code></Error>", "// PDFObject v1.2.3",
		"telerik.web.ui.webresource.axd?version=2017.2.503", "TeLeRiK.WEB.UI.WebResource.axd ... VeRsIoN=2013.2.717",
		`<ScRiPt defer src="https://cdn.polyfill.io/v3/x.js"></script>`, "<CoDe>  NoSuchBucket </CoDe> .. <BucketName>dangling",
		"# HELP go_goroutines total\n# TYPE go_goroutines counter",
	}
	frag := regexp.MustCompile(`[A-Za-z0-9_.:/\-]{3,}`)
	for range 2500 {
		text := make([]rune, 0, 90)
		for range rng.IntN(86) + 5 {
			text = append(text, alphabet[rng.IntN(len(alphabet))])
		}
		if rng.Float64() < 0.6 {
			if fragments := frag.FindAllString(sources[rng.IntN(len(sources))], -1); len(fragments) > 0 {
				cut := rng.IntN(len(text) + 1)
				text = append(append(append([]rune{}, text[:cut]...), []rune(fragments[rng.IntN(len(fragments))])...), text[cut:]...)
			}
		}
		texts = append(texts, string(text))
	}
	pats := compileAll(t, sources)
	for _, text := range texts {
		for _, p := range pats {
			m, err := p.Search(text)
			if err != nil {
				t.Fatalf("search %q: %v", p.Source, err)
			}
			if m != nil && !p.PassesGates(text) {
				t.Fatalf("gate suppressed a match: %q vs %q", p.Source, text)
			}
		}
	}
}

func TestGateFoldSweep(t *testing.T) {
	for _, letter := range "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ" {
		for code := range 0x2201 {
			if code > 0x600 && code < 0x1E00 {
				continue
			}
			char := rune(code)
			foldEquivalent := false
			for x := unicode.SimpleFold(char); ; x = unicode.SimpleFold(x) {
				if x == letter {
					foldEquivalent = true
				}
				if x == char {
					break
				}
			}
			if unicode.ToLower(char) == unicode.ToLower(letter) || unicode.ToUpper(char) == letter {
				foldEquivalent = true
			}
			if foldEquivalent && foldRune(char) != foldRune(letter) {
				t.Fatalf("fold(%U)=%U != fold(%q)=%U", char, foldRune(char), letter, foldRune(letter))
			}
		}
	}
}

func describeGates(g gate) string {
	switch x := g.(type) {
	case nil:
		return "nil"
	case litGate:
		return gateLiteral(x).text
	case allGate:
		parts := make([]string, 0, len(x))
		for _, child := range x {
			parts = append(parts, describeGates(child))
		}
		return "{" + strings.Join(parts, " ") + "}"
	case oneGate:
		parts := make([]string, 0, len(x))
		for _, child := range x {
			parts = append(parts, describeGates(child))
		}
		return "(" + strings.Join(parts, "|") + ")"
	}
	return "?"
}

func TestLiteralGatesShape(t *testing.T) {
	cases := []struct{ src, want string }{
		{`ab+cde`, "cde"}, {`https?://x`, "{http ://x}"}, {`foo bar|baz`, "(foo bar|baz)"}, {`abc?def`, "{ab def}"},
		{`a{2,}bcdef`, "bcdef"}, {`(abc)+`, "abc"}, {`(?:abc)*x`, "nil"}, {`ab(?#c)de`, "abde"}, {`a\bbcd`, "bcd"},
		{`(?i)SET-cookie`, "set-cookie"}, {`(?i:café)-x`, "-x"}, {`(?i)CAFÉ-x`, "nil"}, {`\bAKIA[0-9A-Z]{16}\b`, "AKIA"}, {`gh[ousr]_[A-Za-z0-9]{36}\b`, "gh"},
		{`abc(?i)DEF`, "{abc def}"}, {`x(?=abc)y`, "nil"}, {`(?<=ab)cd`, "cd"}, {`a|`, "nil"}, {``, "nil"}, {`a*`, "nil"},
		{"(?x) a b  # comment\n c", "abc"}, {`(?:a|b|c)de`, "de"}, {`(?:"plain")x`, `"plain"`},
		{`\x41\x42\x43def`, "ABCdef"}, {`ab(?i:cd)ef`, "{ab cd ef}"}, {`(?i)İstanbul`, "nil"},
	}
	for _, c := range cases {
		p, err := CompilePattern(c.src)
		if err != nil {
			t.Fatalf("compile %q: %v", c.src, err)
		}
		if got := describeGates(p.gates); got != c.want {
			t.Fatalf("gates(%q) = %s, want %s", c.src, got, c.want)
		}
	}
}

func TestDecodeUTF8MatchesPythonReplace(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"\xff", "\uFFFD"}, {"\xff\xff", "\uFFFD\uFFFD"}, {"\xe1\x80", "\uFFFD"}, {"\xe1\x80x", "\uFFFDx"},
		{"\xed\xa0\x80", "\uFFFD\uFFFD\uFFFD"}, {"\xc0\xaf", "\uFFFD\uFFFD"}, {"\xe0\x80\x80", "\uFFFD\uFFFD\uFFFD"},
		{"\xf4\x90\x80\x80", "\uFFFD\uFFFD\uFFFD\uFFFD"}, {"\xf0\x82\x82\xac", "\uFFFD\uFFFD\uFFFD\uFFFD"},
		{"a\x80b\x80c", "a\uFFFDb\uFFFDc"}, {"\xe1\x80\xe1\x80", "\uFFFD\uFFFD"}, {"\xf0\x9f", "\uFFFD"},
		{"\xe2(\xa1", "\uFFFD(\uFFFD"}, {"\xf0(\x8c(", "\uFFFD(\uFFFD("}, {"plain", "plain"}, {"caf\xc3\xa9", "café"},
	}
	for _, c := range cases {
		if got := DecodeUTF8([]byte(c.in)); got != c.want {
			t.Fatalf("decode(% x) = %q, want %q", c.in, got, c.want)
		}
	}
}
