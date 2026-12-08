package dynamic

import (
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/ounissi-zakaria/odda/internal/errs"
)

type ScriptInfo struct {
	ScriptID    string
	URL         string
	StartLine   int
	StartColumn int
	EndLine     int
	EndColumn   int
	Length      int
}

type ScriptSearchOptions struct {
	Query           string
	URLFilter       string
	Regex           bool
	IncludeInternal bool
	MaxMatches      int
}

func IsInternalScriptURL(u string) bool {
	if u == "" || u == "<anonymous>" {
		return true
	}
	for _, pfx := range []string{"chrome-extension://", "chrome://", "devtools://", "extensions::", "debugger://"} {
		if strings.HasPrefix(u, pfx) {
			return true
		}
	}
	return false
}

func matchesURLFilter(u, filter string, re *regexp.Regexp) bool {
	if filter == "" {
		return true
	}
	if strings.Contains(u, filter) {
		return true
	}
	return re != nil && re.MatchString(u)
}

func compileOptionalRegex(pattern string) *regexp.Regexp {
	if pattern == "" {
		return nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil
	}
	return re
}

func filterSortedScripts(scripts map[string]ScriptInfo, urlFilter string, includeInternal bool) []ScriptInfo {
	re := compileOptionalRegex(urlFilter)
	items := make([]ScriptInfo, 0, len(scripts))
	for _, info := range scripts {
		if !includeInternal && IsInternalScriptURL(info.URL) {
			continue
		}
		if !matchesURLFilter(info.URL, urlFilter, re) {
			continue
		}
		items = append(items, info)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].URL != items[j].URL {
			return items[i].URL < items[j].URL
		}
		if items[i].StartLine != items[j].StartLine {
			return items[i].StartLine < items[j].StartLine
		}
		return items[i].ScriptID < items[j].ScriptID
	})
	return items
}

func ListLoadedScripts(scripts map[string]ScriptInfo, urlFilter string, includeInternal bool) []map[string]any {
	items := filterSortedScripts(scripts, urlFilter, includeInternal)
	out := make([]map[string]any, 0, len(items))
	for _, info := range items {
		out = append(out, map[string]any{
			"script_id":  info.ScriptID,
			"url":        info.URL,
			"start_line": info.StartLine,
			"end_line":   info.EndLine,
			"length":     info.Length,
		})
	}
	return out
}

func SuggestScriptURLs(target string, scripts map[string]ScriptInfo) []string {
	if target == "" {
		return nil
	}
	stripQuery := func(raw string) string {
		if idx := strings.IndexAny(raw, "?#"); idx >= 0 {
			return raw[:idx]
		}
		return raw
	}
	baseName := func(raw string) string {
		clean := stripQuery(raw)
		if p, err := url.Parse(clean); err == nil && p.Path != "" {
			return path.Base(p.Path)
		}
		return path.Base(clean)
	}
	targetClean := stripQuery(target)
	targetBase := baseName(target)
	seen := map[string]bool{}
	var exactClean, suffixMatch, baseMatch []string
	for _, info := range scripts {
		u := info.URL
		if IsInternalScriptURL(u) || seen[u] {
			continue
		}
		seen[u] = true
		uClean := stripQuery(u)
		switch {
		case uClean == targetClean:
			exactClean = append(exactClean, u)
		case strings.Contains(u, target) || strings.HasSuffix(uClean, "/"+targetClean):
			suffixMatch = append(suffixMatch, u)
		case targetBase != "" && targetBase != "." && targetBase != "/" && baseName(u) == targetBase:
			baseMatch = append(baseMatch, u)
		}
	}
	sort.Strings(exactClean)
	sort.Strings(suffixMatch)
	sort.Strings(baseMatch)
	merged := append(append(exactClean, suffixMatch...), baseMatch...)
	if len(merged) > 5 {
		merged = merged[:5]
	}
	return merged
}

func SearchScripts(cdp Sender, scripts map[string]ScriptInfo, opts ScriptSearchOptions) ([]map[string]any, error) {
	if opts.Query == "" {
		return nil, errs.Param("query is empty")
	}
	maxMatches := opts.MaxMatches
	if maxMatches <= 0 {
		maxMatches = 50
	}
	var queryRe *regexp.Regexp
	if opts.Regex {
		var err error
		queryRe, err = regexp.Compile(opts.Query)
		if err != nil {
			return nil, errs.Param("invalid regex %q: %s", opts.Query, err)
		}
	}
	targets := filterSortedScripts(scripts, opts.URLFilter, opts.IncludeInternal)
	matches := []map[string]any{}
	for _, info := range targets {
		if len(matches) >= maxMatches {
			break
		}
		resp, err := cdp.Send("Debugger.getScriptSource", map[string]any{"scriptId": info.ScriptID})
		if err != nil {
			continue
		}
		src, _ := resp["scriptSource"].(string)
		if src == "" {
			continue
		}
		lines := strings.Split(src, "\n")
		for relLine, lineText := range lines {
			if len(matches) >= maxMatches {
				break
			}
			locs := findLineMatches(lineText, opts.Query, queryRe, maxMatches-len(matches))
			for _, span := range locs {
				col := utf16Len(lineText[:span[0]])
				absLine := info.StartLine + relLine
				if relLine == 0 {
					col += info.StartColumn
				}
				matches = append(matches, map[string]any{
					"script_id": info.ScriptID,
					"url":       info.URL,
					"line":      absLine,
					"col":       col,
					"match":     lineText[span[0]:span[1]],
					"snippet":   excerptAround(lineText, span[0], span[1], 60),
				})
				if len(matches) >= maxMatches {
					break
				}
			}
		}
	}
	return matches, nil
}

func findLineMatches(line, query string, re *regexp.Regexp, capCount int) [][2]int {
	if re != nil {
		raw := re.FindAllStringIndex(line, capCount)
		out := make([][2]int, 0, len(raw))
		for _, pair := range raw {
			out = append(out, [2]int{pair[0], pair[1]})
		}
		return out
	}
	var out [][2]int
	pos := 0
	for len(out) < capCount && pos <= len(line) {
		idx := strings.Index(line[pos:], query)
		if idx < 0 {
			break
		}
		start := pos + idx
		end := start + len(query)
		out = append(out, [2]int{start, end})
		pos = end
		if len(query) == 0 {
			break
		}
	}
	return out
}

func excerptAround(line string, start, end, radius int) string {
	lo := start - radius
	if lo < 0 {
		lo = 0
	}
	for lo > 0 && (line[lo]&0xC0) == 0x80 {
		lo--
	}
	hi := end + radius
	if hi > len(line) {
		hi = len(line)
	}
	for hi < len(line) && (line[hi]&0xC0) == 0x80 {
		hi++
	}
	prefix, suffix := "", ""
	if lo > 0 {
		prefix = "..."
	}
	if hi < len(line) {
		suffix = "..."
	}
	return prefix + strings.TrimRight(line[lo:hi], "\r") + suffix
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}
