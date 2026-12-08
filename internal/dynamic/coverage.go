// See ADR-0005.
package dynamic

import (
	"strings"
	"unicode/utf16"
)

type CoverageOptions struct {
	URLFilter       string
	OnlyExecuted    bool
	IncludeInternal bool
	Summary         bool
	WithLines       bool
	Delta           bool
}

type coverageRange struct {
	start, end, count int
}

type rangeKey struct {
	start, end int
}

type fnKey struct {
	name  string
	start int
	end   int
}

type coverageFn struct {
	name   any
	ranges []coverageRange
	index  map[rangeKey]int
}

type scriptKey struct {
	url       string
	startLine int
	startCol  int
	anonID    string
}

type coverageScript struct {
	url       any
	scriptID  string
	startLine int
	startCol  int
	source    string
	functions []*coverageFn
	index     map[fnKey]*coverageFn
}

type Accumulator struct {
	scripts []*coverageScript
	index   map[scriptKey]*coverageScript
}

func asInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func NewAccumulator() *Accumulator {
	return &Accumulator{index: map[scriptKey]*coverageScript{}}
}

func ParseCoverageDelta(raw map[string]any, scriptMap map[string]ScriptInfo) *Accumulator {
	acc := NewAccumulator()
	for _, e := range asList(raw["result"]) {
		entry := asMap(e)
		scriptID, _ := entry["scriptId"].(string)
		u, _ := entry["url"].(string)
		var info ScriptInfo
		if m, ok := scriptMap[scriptID]; ok {
			info = m
			if u == "" {
				u = m.URL
			}
		}
		var urlVal any
		if u != "" {
			urlVal = u
		}
		key := makeScriptKey(u, info.StartLine, info.StartColumn, scriptID)
		s := acc.script(key, urlVal, scriptID, info.StartLine, info.StartColumn)
		for _, f := range asList(entry["functions"]) {
			fn := asMap(f)
			fnNameStr, _ := fn["functionName"].(string)
			var fnName any
			if fnNameStr != "" {
				fnName = fnNameStr
			}
			rawRanges := asList(fn["ranges"])
			outerStart, outerEnd := -1, -1
			if len(rawRanges) > 0 {
				first := asMap(rawRanges[0])
				outerStart = asInt(first["startOffset"])
				outerEnd = asInt(first["endOffset"])
			}
			cf := s.fn(fnKey{name: fnNameStr, start: outerStart, end: outerEnd}, fnName)
			for _, r := range rawRanges {
				rg := asMap(r)
				cf.addRange(asInt(rg["startOffset"]), asInt(rg["endOffset"]), asInt(rg["count"]))
			}
		}
	}
	return acc
}

func makeScriptKey(u string, startLine, startCol int, scriptID string) scriptKey {
	if u == "" {
		return scriptKey{anonID: scriptID}
	}
	return scriptKey{url: u, startLine: startLine, startCol: startCol}
}

func (a *Accumulator) script(key scriptKey, urlVal any, scriptID string, startLine, startCol int) *coverageScript {
	if s, ok := a.index[key]; ok {
		if scriptID != "" {
			s.scriptID = scriptID
		}
		return s
	}
	s := &coverageScript{
		url:       urlVal,
		scriptID:  scriptID,
		startLine: startLine,
		startCol:  startCol,
		index:     map[fnKey]*coverageFn{},
	}
	a.index[key] = s
	a.scripts = append(a.scripts, s)
	return s
}

func (s *coverageScript) fn(key fnKey, name any) *coverageFn {
	if f, ok := s.index[key]; ok {
		return f
	}
	f := &coverageFn{name: name, index: map[rangeKey]int{}}
	s.index[key] = f
	s.functions = append(s.functions, f)
	return f
}

func (f *coverageFn) addRange(start, end, count int) {
	key := rangeKey{start: start, end: end}
	if i, ok := f.index[key]; ok {
		f.ranges[i].count += count
		return
	}
	f.index[key] = len(f.ranges)
	f.ranges = append(f.ranges, coverageRange{start: start, end: end, count: count})
}

func (a *Accumulator) Merge(other *Accumulator) {
	if other == nil {
		return
	}
	for _, os := range other.scripts {
		u, _ := os.url.(string)
		key := makeScriptKey(u, os.startLine, os.startCol, os.scriptID)
		s := a.script(key, os.url, os.scriptID, os.startLine, os.startCol)
		if os.source != "" && s.source == "" {
			s.source = os.source
		}
		for _, of := range os.functions {
			fnNameStr, _ := of.name.(string)
			outerStart, outerEnd := -1, -1
			if len(of.ranges) > 0 {
				outerStart = of.ranges[0].start
				outerEnd = of.ranges[0].end
			}
			cf := s.fn(fnKey{name: fnNameStr, start: outerStart, end: outerEnd}, of.name)
			for _, r := range of.ranges {
				cf.addRange(r.start, r.end, r.count)
			}
		}
	}
}

func (a *Accumulator) CacheExecutedSources(cdp Sender) {
	if cdp == nil {
		return
	}
	for _, s := range a.scripts {
		u, _ := s.url.(string)
		if IsInternalScriptURL(u) || s.source != "" || s.scriptID == "" || !scriptHasExecution(s) {
			continue
		}
		resp, err := cdp.Send("Debugger.getScriptSource", map[string]any{"scriptId": s.scriptID})
		if err != nil {
			continue
		}
		if src, _ := resp["scriptSource"].(string); src != "" {
			s.source = src
		}
	}
}

func scriptHasExecution(s *coverageScript) bool {
	for _, f := range s.functions {
		for _, r := range f.ranges {
			if r.count > 0 {
				return true
			}
		}
	}
	return false
}

func (a *Accumulator) Format(cdp Sender, opts CoverageOptions) map[string]any {
	urlRe := compileOptionalRegex(opts.URLFilter)
	sources := map[string]*utf16LineIndex{}
	getLineIndex := func(s *coverageScript) *utf16LineIndex {
		if !opts.WithLines {
			return nil
		}
		cacheKey := s.scriptID
		if cacheKey == "" {
			u, _ := s.url.(string)
			cacheKey = u
		}
		if idx, ok := sources[cacheKey]; ok {
			return idx
		}
		src := s.source
		if src == "" && cdp != nil && s.scriptID != "" {
			if resp, err := cdp.Send("Debugger.getScriptSource", map[string]any{"scriptId": s.scriptID}); err == nil {
				src, _ = resp["scriptSource"].(string)
			}
		}
		if src == "" {
			sources[cacheKey] = nil
			return nil
		}
		idx := newUTF16LineIndex(src, s.startLine, s.startCol)
		sources[cacheKey] = idx
		return idx
	}

	scripts := []any{}
	for _, s := range a.scripts {
		u, _ := s.url.(string)
		if !opts.IncludeInternal && IsInternalScriptURL(u) {
			continue
		}
		if !matchesURLFilter(u, opts.URLFilter, urlRe) {
			continue
		}
		if opts.OnlyExecuted && !scriptHasExecution(s) {
			continue
		}
		if opts.Summary {
			if sum, ok := formatScriptSummary(s, opts.OnlyExecuted, getLineIndex(s)); ok {
				scripts = append(scripts, sum)
			}
			continue
		}
		lineIdx := getLineIndex(s)
		functions := []any{}
		for _, f := range s.functions {
			ranges := []any{}
			for _, r := range f.ranges {
				if opts.OnlyExecuted && r.count == 0 {
					continue
				}
				entry := map[string]any{"startOffset": r.start, "endOffset": r.end, "count": r.count}
				if lineIdx != nil {
					sl, sc := lineIdx.pos(r.start)
					el, ec := lineIdx.pos(r.end)
					entry["start_line"] = sl
					entry["start_col"] = sc
					entry["end_line"] = el
					entry["end_col"] = ec
					if snip := lineIdx.snippet(r.start, r.end, 120); snip != "" {
						entry["snippet"] = snip
					}
				}
				ranges = append(ranges, entry)
			}
			if opts.OnlyExecuted && len(ranges) == 0 {
				continue
			}
			functions = append(functions, map[string]any{"name": f.name, "ranges": ranges})
		}
		if opts.OnlyExecuted && len(functions) == 0 {
			continue
		}
		scriptOut := map[string]any{"url": s.url, "functions": functions}
		if s.scriptID != "" {
			scriptOut["script_id"] = s.scriptID
		}
		if s.startLine > 0 || s.startCol > 0 {
			scriptOut["start_line"] = s.startLine
			scriptOut["start_col"] = s.startCol
		}
		scripts = append(scripts, scriptOut)
	}
	return map[string]any{"scripts": scripts}
}

func formatScriptSummary(s *coverageScript, onlyExecuted bool, lineIdx *utf16LineIndex) (map[string]any, bool) {
	fnTotal := len(s.functions)
	fnExec := 0
	rangesTotal := 0
	rangesExec := 0
	executed := []map[string]any{}
	for _, f := range s.functions {
		maxCount := 0
		for _, r := range f.ranges {
			rangesTotal++
			if r.count > 0 {
				rangesExec++
				if r.count > maxCount {
					maxCount = r.count
				}
			}
		}
		if maxCount > 0 {
			fnExec++
			item := map[string]any{"name": f.name, "count": maxCount}
			if len(f.ranges) > 0 {
				item["startOffset"] = f.ranges[0].start
				item["endOffset"] = f.ranges[0].end
				if lineIdx != nil {
					sl, sc := lineIdx.pos(f.ranges[0].start)
					item["start_line"] = sl
					item["start_col"] = sc
					if snip := lineIdx.snippet(f.ranges[0].start, f.ranges[0].end, 100); snip != "" {
						item["snippet"] = snip
					}
				}
			}
			executed = append(executed, item)
		}
	}
	if onlyExecuted && fnExec == 0 {
		return nil, false
	}
	out := map[string]any{
		"url":                s.url,
		"functions_total":    fnTotal,
		"functions_executed": fnExec,
		"ranges_total":       rangesTotal,
		"ranges_executed":    rangesExec,
		"executed_functions": executed,
	}
	if s.scriptID != "" {
		out["script_id"] = s.scriptID
	}
	if s.startLine > 0 || s.startCol > 0 {
		out["start_line"] = s.startLine
		out["start_col"] = s.startCol
	}
	return out, true
}

type utf16LineIndex struct {
	src        string
	startLine  int
	startCol   int
	lineUTF16  []int
	utf16Bytes []int
}

func newUTF16LineIndex(src string, startLine, startCol int) *utf16LineIndex {
	lineUTF16 := []int{0}
	utf16Bytes := make([]int, 0, len(src)+1)
	uPos := 0
	for bytePos, r := range src {
		rl := utf16.RuneLen(r)
		for range rl {
			utf16Bytes = append(utf16Bytes, bytePos)
		}
		uPos += rl
		if r == '\n' {
			lineUTF16 = append(lineUTF16, uPos)
		}
	}
	utf16Bytes = append(utf16Bytes, len(src))
	return &utf16LineIndex{
		src:        src,
		startLine:  startLine,
		startCol:   startCol,
		lineUTF16:  lineUTF16,
		utf16Bytes: utf16Bytes,
	}
}

func (idx *utf16LineIndex) pos(offset int) (int, int) {
	if offset < 0 {
		offset = 0
	}
	lo, hi := 0, len(idx.lineUTF16)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if idx.lineUTF16[mid] <= offset {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	col := offset - idx.lineUTF16[lo]
	if lo == 0 {
		col += idx.startCol
	}
	return idx.startLine + lo, col
}

func (idx *utf16LineIndex) snippet(start, end, maxChars int) string {
	if len(idx.utf16Bytes) == 0 {
		return ""
	}
	clamp := func(off int) int {
		if off < 0 {
			return 0
		}
		if off >= len(idx.utf16Bytes) {
			return idx.utf16Bytes[len(idx.utf16Bytes)-1]
		}
		return idx.utf16Bytes[off]
	}
	bStart := clamp(start)
	bEnd := clamp(end)
	if bEnd <= bStart {
		return ""
	}
	raw := strings.TrimSpace(idx.src[bStart:bEnd])
	raw = strings.ReplaceAll(raw, "\r\n", " ")
	raw = strings.ReplaceAll(raw, "\n", " ")
	runes := []rune(raw)
	if len(runes) > maxChars {
		return string(runes[:maxChars]) + "..."
	}
	return raw
}

func Start(cdp Sender) error {
	if _, err := cdp.Send("Profiler.enable", map[string]any{}); err != nil {
		return err
	}
	if _, err := cdp.Send("Profiler.start", map[string]any{}); err != nil {
		return err
	}
	_, err := cdp.Send("Profiler.startPreciseCoverage", map[string]any{"callCount": true, "detailed": true})
	return err
}

func TakePreciseCoverage(cdp Sender, scriptMap map[string]ScriptInfo) (*Accumulator, error) {
	raw, err := cdp.Send("Profiler.takePreciseCoverage", map[string]any{})
	if err != nil {
		return nil, err
	}
	return ParseCoverageDelta(raw, scriptMap), nil
}

func Stop(cdp Sender) error {
	_, _ = cdp.Send("Profiler.stopPreciseCoverage", map[string]any{})
	if _, err := cdp.Send("Profiler.stop", map[string]any{}); err != nil {
		return err
	}
	_, _ = cdp.Send("Profiler.disable", map[string]any{})
	return nil
}
