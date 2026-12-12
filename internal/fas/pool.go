package fas

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/httpx"
)

// See ADR-0046.
type candidate struct {
	name  string
	value string
}

const maxParamLength = 32

type poolInput struct {
	where     Where
	request   []byte
	respHead  []byte
	respBody  []byte
	respCT    string
	flipped   []key
	snap      snapshot
	wordlists [][]string
	max       int
}

func buildPool(in poolInput) []candidate {
	var keys []key
	keys = append(keys, bodyKeys(in.respCT, in.respBody)...)
	keys = append(keys, in.flipped...)
	keys = append(keys, rankedJSONKeys(in.snap.json, requestKeySet(in.request))...)
	for _, w := range Words(in.respHead) {
		keys = append(keys, key{name: w})
	}
	for _, w := range Words(in.respBody) {
		keys = append(keys, key{name: w})
	}
	for _, w := range Words(in.request) {
		keys = append(keys, key{name: w})
	}
	for _, c := range in.snap.cands {
		keys = append(keys, key{name: c, flag: in.snap.flags[c]})
	}
	for _, w := range in.snap.words {
		keys = append(keys, key{name: w})
	}
	if in.where == WhereHeaders {
		for i := range keys {
			keys[i].name = normaliseHeaderWord(keys[i].name)
		}
	}
	blacklist := requestBlacklist(in.where, in.request)
	if in.where == WhereHeaders {
		for h := range framingHeaders {
			blacklist[h] = true
		}
	}
	seen := map[string]bool{}
	var pool []candidate
	add := func(k key) {
		if in.where == WhereHeaders {
			k.name = strings.ToLower(k.name)
		}
		if k.name == "" || seen[k.name] || blacklist[k.name] {
			return
		}
		if in.where == WhereHeaders && isDigit(k.name[0]) {
			return
		}
		seen[k.name] = true
		pool = append(pool, candidate{name: k.name, value: invert(k.flag)})
	}
	for _, k := range keys {
		k.name = truncate(k.name, maxParamLength)
		add(k)
	}
	for _, wl := range in.wordlists {
		for _, name := range wl {
			add(key{name: name})
		}
	}
	for _, name := range basicList(in.where) {
		add(key{name: name})
	}
	for _, name := range wafParams() {
		add(key{name: name})
	}

	var flagged, plain []candidate
	for _, c := range pool {
		if c.value != "" {
			flagged = append(flagged, c)
		} else {
			plain = append(plain, c)
		}
	}
	pool = append(flagged, plain...)
	if in.max > 0 && len(pool) > in.max {
		pool = pool[:in.max]
	}
	return pool
}

var leadingHeaderSepRe = regexp.MustCompile(`^[_-]+`)

func normaliseHeaderWord(name string) string {
	name = headerCharRe.ReplaceAllString(strings.ToLower(name), "")
	return leadingHeaderSepRe.ReplaceAllString(name, "")
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func leaf(name string) string {
	if strings.HasSuffix(name, "]") {
		if i := strings.LastIndexByte(name, '['); i > 0 {
			return name[i+1 : len(name)-1]
		}
	}
	return name
}

func requestKeySet(request []byte) map[string]bool {
	set := map[string]bool{}
	for _, k := range requestKeys(request) {
		set[k.name] = true
		set[leaf(k.name)] = true
	}
	return set
}

func rankedJSONKeys(groups [][]key, requestSet map[string]bool) []key {
	byMatches := map[int][]key{}
	var counts []int
	for _, keys := range groups {
		matches := 0
		for _, k := range keys {
			if requestSet[k.name] || requestSet[leaf(k.name)] {
				matches++
			}
		}
		group, seen := byMatches[matches], map[string]bool{}
		for _, k := range keys {
			if matches < 1 {
				k.name = leaf(k.name)
			}
			if !seen[k.name] {
				seen[k.name] = true
				group = append(group, k)
			}
		}
		if _, ok := byMatches[matches]; !ok {
			counts = append(counts, matches)
		}
		byMatches[matches] = group
	}
	sort.Sort(sort.Reverse(sort.IntSlice(counts)))
	var out []key
	for _, matches := range counts {
		group := byMatches[matches]
		sort.SliceStable(group, func(i, j int) bool { return len(group[i].name) < len(group[j].name) })
		out = append(out, group...)
	}
	return out
}

func requestBlacklist(where Where, request []byte) map[string]bool {
	blacklist := map[string]bool{}
	head := flowstore.SplitHead(request)
	req, err := httpx.ParseRequestHead(head)
	if err != nil {
		return blacklist
	}
	switch where {
	case WhereURL, WhereBody:
		if _, rawQuery, ok := strings.Cut(req.Target, "?"); ok {
			for _, k := range queryKeys(rawQuery) {
				blacklist[k.name] = true
			}
		}
		for _, k := range bodyKeys(mediaType(req.Headers.ContentType()), request[len(head):]) {
			blacklist[k.name] = true
			blacklist[leaf(k.name)] = true
		}
	case WhereCookies:
		for _, name := range cookieNames(strings.Join(req.Headers.GetAll("Cookie"), "; ")) {
			blacklist[name] = true
		}
	case WhereHeaders:
		for _, h := range req.Headers {
			blacklist[strings.ToLower(h.Name)] = true
		}
	}
	return blacklist
}
