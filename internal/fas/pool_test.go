package fas

import (
	"reflect"
	"strings"
	"testing"
)

type poolCase struct {
	where     Where
	request   string
	respHead  string
	respBody  string
	respCT    string
	flipped   []key
	snap      snapshot
	wordlists [][]string
	max       int
}

func buildPoolCase(in poolCase) []candidate {
	return buildPool(poolInput{
		where:     in.where,
		request:   []byte(in.request),
		respHead:  []byte(in.respHead),
		respBody:  []byte(in.respBody),
		respCT:    in.respCT,
		flipped:   in.flipped,
		snap:      in.snap,
		wordlists: in.wordlists,
		max:       in.max,
	})
}

func poolNames(pool []candidate) []string {
	out := make([]string, len(pool))
	for i, c := range pool {
		out[i] = c.name
	}
	return out
}

func assertTail(t *testing.T, pool []candidate, want []string, where Where, request string) {
	t.Helper()
	headerMode := where == WhereHeaders
	known := append(append([]string{}, want...), blacklistNames(requestBlacklist(where, []byte(request)))...)
	tail := unseen(append(append([]string{}, basicList(where)...), wafParams()...), known)
	if headerMode {
		for i := range tail {
			tail[i] = strings.ToLower(tail[i])
		}
	}
	got := poolNames(pool[len(want):])
	if !reflect.DeepEqual(got, tail) {
		for i := 0; i < len(got) && i < len(tail); i++ {
			if got[i] != tail[i] {
				t.Fatalf("basic list then wafparams must follow the wordlists; first difference at %d: got %v, want %v", i, got[max(i-2, 0):i+3], tail[max(i-2, 0):i+3])
			}
		}
		t.Fatalf("tail length = %d, want %d", len(got), len(tail))
	}
}

func blacklistNames(m map[string]bool) []string {
	var out []string
	for name := range m {
		out = append(out, name)
	}
	return out
}

func unseen(names, seen []string) []string {
	known := map[string]bool{}
	for _, s := range seen {
		known[s] = true
	}
	var out []string
	for _, n := range names {
		if !known[n] {
			known[n] = true
			out = append(out, n)
		}
	}
	return out
}

func hasName(pool []candidate, name string) bool {
	for _, c := range pool {
		if c.name == name {
			return true
		}
	}
	return false
}

func TestPoolOrderFollowsParamMinerStages(t *testing.T) {
	pool := buildPoolCase(poolCase{
		where:    WhereURL,
		request:  "POST /api/items?limit=10 HTTP/1.1\r\nHost: h.example.com\r\nContent-Type: application/json\r\n\r\n{\"query\": \"x\"}",
		respHead: "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nX-Custom-Thing: 1\r\n\r\n",
		respBody: `{"items": [], "total": 5}`,
		respCT:   "application/json",
		flipped:  []key{{name: "flippedKey"}},
		snap: snapshot{
			cands: []string{"htmlkey", "verbose"},
			flags: map[string]string{"verbose": "true"},
			words: []string{"savedword"},
			json: [][]key{
				{{name: "limit"}, {name: "page"}, {name: "sort"}},
				{{name: "query"}, {name: "q"}, {name: "offset"}, {name: "user[name]"}},
				{{name: "alpha"}, {name: "beta[name]"}},
			},
		},
		wordlists: [][]string{{"wl_one", "wl_two"}},
	})
	want := []string{
		"verbose", "items", "total", "flippedKey",
		"q", "page", "sort", "offset", "user[name]", "name", "alpha",
		"htmlkey",
		"wl_one", "wl_two",
		"api", "Host", "Content-Type", "Content", "Type", "x",
		"X-Custom-Thing", "X", "Custom", "Thing",
		"savedword",
	}
	if got := poolNames(pool[:len(want)]); !reflect.DeepEqual(got, want) {
		t.Fatalf("pool prefix =\n%v\nwant\n%v", got, want)
	}
	if pool[0].value != "false" {
		t.Fatalf("flag-valued key must be probed first with its inverted value: %+v", pool[0])
	}
	assertTail(t, pool, want, WhereURL, "POST /api/items?limit=10 HTTP/1.1\r\nHost: h.example.com\r\nContent-Type: application/json\r\n\r\n{\"query\": \"x\"}")
	for _, c := range pool[1:] {
		if c.value != "" {
			t.Fatalf("unexpected value probe: %+v", c)
		}
	}
}

func TestPoolRankingOrdersGroupsByOverlapThenLength(t *testing.T) {
	pool := buildPoolCase(poolCase{
		where:   WhereURL,
		request: "GET /search?term=x&mode=y HTTP/1.1\r\nHost: h.example.com\r\n\r\n",
		snap: snapshot{
			json: [][]key{
				{{name: "term"}, {name: "mode"}, {name: "zzz"}},
				{{name: "mode"}, {name: "aa"}},
				{{name: "solo"}, {name: "a"}},
			},
		},
	})
	want := []string{"zzz", "aa", "a", "solo"}
	if got := poolNames(pool[:len(want)]); !reflect.DeepEqual(got, want) {
		t.Fatalf("ranked keys = %v, want %v", got, want)
	}
}

func TestPoolZeroOverlapResponsesContributeLeafNamesWithFlags(t *testing.T) {
	pool := buildPoolCase(poolCase{
		where: WhereURL,
		snap: snapshot{
			json: [][]key{
				{{name: "cfg"}, {name: "cfg[verbose]", flag: "true"}, {name: "list"}, {name: "list[0]", flag: "1"}, {name: "dup"}},
				{{name: "other[dup]"}},
			},
		},
	})
	want := []candidate{{name: "0", value: "0"}, {name: "verbose", value: "false"}, {name: "cfg"}, {name: "dup"}, {name: "list"}}
	if got := pool[:len(want)]; !reflect.DeepEqual(got, want) {
		t.Fatalf("zero-overlap keys = %+v, want %+v", got, want)
	}
}

func TestPoolFlagValuedKeysProbedFirstInEncounterOrder(t *testing.T) {
	pool := buildPoolCase(poolCase{
		where:    WhereURL,
		request:  "GET / HTTP/1.1\r\nHost: h.example.com\r\n\r\n",
		respBody: `{"debug": false, "other": "x", "trace": 0}`,
		respCT:   "application/json",
		snap: snapshot{
			cands: []string{"plain", "verbose"},
			flags: map[string]string{"verbose": "1"},
			words: []string{"limit"},
		},
		wordlists: [][]string{{"wlflag"}},
	})
	want := []candidate{
		{name: "debug", value: "true"}, {name: "trace", value: "1"}, {name: "verbose", value: "0"},
		{name: "other"}, {name: "plain"},
		{name: "wlflag"},
		{name: "false"}, {name: "x"}, {name: "Host"}, {name: "limit"},
	}
	if got := pool[:len(want)]; !reflect.DeepEqual(got, want) {
		t.Fatalf("pool = %+v, want %+v", got, want)
	}
}

func TestPoolHeaderModeNormalisesKeysAndWords(t *testing.T) {
	pool := buildPoolCase(poolCase{
		where:    WhereHeaders,
		request:  "GET / HTTP/1.1\r\nHost: h.example.com\r\nUser-Agent: probe\r\n\r\n",
		respHead: "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nX-Frame-Options: DENY\r\n\r\n",
		respBody: `<a href="/x?a=1&debug=true">__Leading-Word Trailing.</a>`,
		respCT:   "text/html",
		snap: snapshot{
			cands: []string{"Content-Security-Policy", "9bad", "--dashed"},
			words: []string{"__under_score", "9word"},
		},
		wordlists: [][]string{{"X-Custom", "9bad", "x-frame-options"}},
	})
	want := []string{
		"a", "debug",
		"content-security-policy", "dashed",
		"x-custom", "x-frame-options",
		"href", "x", "true", "leading-word", "trailing", "leading", "word",
		"user", "agent",
		"content-type", "content", "type", "frame", "options",
		"under_score",
	}
	if got := poolNames(pool[:len(want)]); !reflect.DeepEqual(got, want) {
		t.Fatalf("header pool =\n%v\nwant\n%v", got, want)
	}
	if pool[0].value != "0" || pool[1].value != "false" {
		t.Fatalf("flag-valued header keys = %+v", pool[:2])
	}
	assertTail(t, pool, want, WhereHeaders, "GET / HTTP/1.1\r\nHost: h.example.com\r\nUser-Agent: probe\r\n\r\n")
	for _, name := range poolNames(pool) {
		if name == "host" || name == "user-agent" || name == "9bad" || name == "9word" {
			t.Fatalf("blacklisted or invalid header candidate %q in pool", name)
		}
	}
}

func TestPoolBlacklistsTheRequestsOwnKeysPerSurface(t *testing.T) {
	base := poolCase{
		request:   "POST /items?limit=5 HTTP/1.1\r\nHost: h.example.com\r\nCookie: session=abc\r\nContent-Type: application/x-www-form-urlencoded\r\n\r\nq=x&sort=asc",
		respBody:  `{"limit": 1, "sort": 2, "q": 3, "session": 4, "fresh": 5}`,
		respCT:    "application/json",
		wordlists: [][]string{{"limit", "sort", "q", "session", "wl"}},
	}
	for _, tc := range []struct {
		where   Where
		absent  []string
		present []string
	}{
		{WhereURL, []string{"limit", "sort", "q"}, []string{"session", "fresh", "wl"}},
		{WhereBody, []string{"limit", "sort", "q"}, []string{"session", "fresh", "wl"}},
		{WhereCookies, []string{"session"}, []string{"limit", "sort", "q", "fresh", "wl"}},
	} {
		pool := buildPoolCase(poolCase{where: tc.where, request: base.request, respBody: base.respBody, respCT: base.respCT, wordlists: base.wordlists})
		for _, name := range tc.absent {
			if hasName(pool, name) {
				t.Fatalf("%s: request key %q must be blacklisted: %v", tc.where, name, poolNames(pool)[:8])
			}
		}
		for _, name := range tc.present {
			if !hasName(pool, name) {
				t.Fatalf("%s: %q missing from pool", tc.where, name)
			}
		}
	}
	pool := buildPoolCase(poolCase{where: WhereHeaders, request: "GET / HTTP/1.1\r\nHost: h.example.com\r\nX-Debug: 1\r\n\r\n", wordlists: [][]string{{"X-Debug", "x-trace"}}})
	if hasName(pool, "x-debug") || hasName(pool, "host") || !hasName(pool, "x-trace") {
		t.Fatalf("request header names must be blacklisted in header mode: %v", poolNames(pool)[:6])
	}
}

func TestPoolHeaderModeExcludesHopByHopAndBoringHarvestedHeaders(t *testing.T) {
	pool := buildPoolCase(poolCase{
		where:    WhereHeaders,
		request:  "GET / HTTP/1.1\r\nHost: h.example.com\r\n\r\n",
		respHead: "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: keep-alive\r\nContent-Length: 0\r\nUpgrade: h2c\r\nTE: trailers\r\nX-Custom-Resp: 1\r\n\r\n",
		snap: snapshot{
			words: []string{"Transfer-Encoding", "Keep-Alive", "Proxy-Connection", "TE", "X-Host-Word"},
			cands: []string{"transfer-encoding", "content-length", "x-cand"},
		},
		wordlists: [][]string{{"Transfer-Encoding", "TE", "Connection", "Upgrade", "X-From-WL"}},
	})
	for _, banned := range []string{"transfer-encoding", "content-length", "connection", "host", "upgrade", "te", "keep-alive", "proxy-connection"} {
		if hasName(pool, banned) {
			t.Fatalf("hop-by-hop/framing header %q must never enter header pool", banned)
		}
	}
	for _, kept := range []string{"x-custom-resp", "x-host-word", "x-cand", "x-from-wl"} {
		if !hasName(pool, kept) {
			t.Fatalf("expected non-framing header %q in pool", kept)
		}
	}
}

func TestPoolDropsOverlengthWordsAndKeepsStructuralKeysWhole(t *testing.T) {
	structLong := "filter[exclude_renewal_with_service]"
	structTooLong := strings.Repeat("s", 129)
	wordLong := strings.Repeat("w", 40)
	wlLong := strings.Repeat("l", 140)
	pool := buildPoolCase(poolCase{
		where:    WhereURL,
		request:  "GET / HTTP/1.1\r\nHost: h.example.com\r\n\r\n",
		respBody: `{"` + structLong + `": 1, "` + structTooLong + `": 2, "short": "` + wordLong + `"}`,
		respCT:   "application/json",
		snap: snapshot{
			words: []string{wordLong, "2026", "user.id"},
		},
		wordlists: [][]string{{wlLong, "wl"}},
	})
	if !hasName(pool, structLong) {
		t.Fatalf("structural key >32 runes must stay whole: %+v", pool[:6])
	}
	if hasName(pool, structLong[:32]) {
		t.Fatalf("structural key must not be truncated at 32: %+v", pool[:6])
	}
	if hasName(pool, structTooLong) || hasName(pool, structTooLong[:128]) {
		t.Fatalf("structural key >128 runes must be dropped: %+v", pool[:6])
	}
	if hasName(pool, wordLong) || hasName(pool, wordLong[:32]) || hasName(pool, "2026") {
		t.Fatalf("overlength or pure-digit flat words must be dropped: %+v", pool[:10])
	}
	if !hasName(pool, "user.id") {
		t.Fatalf("dotted word <=32 runes must be kept: %+v", pool[:10])
	}
	if !hasName(pool, wlLong) {
		t.Fatalf("wordlist entries are kept verbatim: %+v", pool[:10])
	}
	capped := buildPoolCase(poolCase{where: WhereURL, request: "GET / HTTP/1.1\r\nHost: h.example.com\r\n\r\n", max: 2})
	if len(capped) != 2 {
		t.Fatalf("max_candidates = 2 must cap the pool, got %d", len(capped))
	}
}

func TestLeaf(t *testing.T) {
	for in, want := range map[string]string{"user[name]": "name", "users[id]": "id", "a[b][c]": "c", "plain": "plain", "odd]": "odd]"} {
		if got := leaf(in); got != want {
			t.Fatalf("leaf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPoolSkipsBinaryResponseBody(t *testing.T) {
	pool := buildPoolCase(poolCase{
		where:    WhereURL,
		request:  "GET /dl HTTP/1.1\r\nHost: h.example.com\r\n\r\n",
		respBody: "Cr24\x03\x00\x00\x00UniqueBinaryToken",
		respCT:   "text/html",
	})
	if hasName(pool, "UniqueBinaryToken") {
		t.Fatalf("binary response body leaked into pool")
	}
	poolBinCT := buildPoolCase(poolCase{
		where:    WhereURL,
		request:  "GET /img HTTP/1.1\r\nHost: h.example.com\r\n\r\n",
		respBody: "UniqueImageToken",
		respCT:   "image/png",
	})
	if hasName(poolBinCT, "UniqueImageToken") {
		t.Fatalf("non-texty response body leaked into pool")
	}
}
