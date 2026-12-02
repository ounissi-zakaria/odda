// See ADR-0005.
package dynamic

type coverageRange struct {
	start, end, count int
}

type coverageFn struct {
	name   any
	ranges []coverageRange
	index  map[coverageRange]int
}

type coverageScript struct {
	url       any
	functions []*coverageFn
	index     map[any]*coverageFn
}

type Accumulator struct {
	scripts []*coverageScript
	index   map[any]*coverageScript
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

func formatCoverage(raw map[string]any, scriptMap map[string]string) map[string]any {
	scripts := []any{}
	for _, e := range asList(raw["result"]) {
		entry := asMap(e)
		scriptID, _ := entry["scriptId"].(string)
		var url any
		if u, _ := entry["url"].(string); u != "" {
			url = u
		} else if m, _ := scriptMap[scriptID]; m != "" {
			url = m
		}
		functions := []any{}
		for _, f := range asList(entry["functions"]) {
			fn := asMap(f)
			ranges := []any{}
			for _, r := range asList(fn["ranges"]) {
				rg := asMap(r)
				ranges = append(ranges, map[string]any{
					"startOffset": asInt(rg["startOffset"]),
					"endOffset":   asInt(rg["endOffset"]),
					"count":       asInt(rg["count"]),
				})
			}
			var name any
			if n, _ := fn["functionName"].(string); n != "" {
				name = n
			}
			functions = append(functions, map[string]any{"name": name, "ranges": ranges})
		}
		scripts = append(scripts, map[string]any{"url": url, "functions": functions})
	}
	return map[string]any{"scripts": scripts}
}

func NewAccumulator() *Accumulator {
	return &Accumulator{index: map[any]*coverageScript{}}
}

func (a *Accumulator) script(url any) *coverageScript {
	if s, ok := a.index[url]; ok {
		return s
	}
	s := &coverageScript{url: url, index: map[any]*coverageFn{}}
	a.index[url] = s
	a.scripts = append(a.scripts, s)
	return s
}

func (s *coverageScript) fn(name any) *coverageFn {
	if f, ok := s.index[name]; ok {
		return f
	}
	f := &coverageFn{name: name, index: map[coverageRange]int{}}
	s.index[name] = f
	s.functions = append(s.functions, f)
	return f
}

func (a *Accumulator) MergeDelta(delta map[string]any) {
	for _, e := range asList(delta["scripts"]) {
		entry := asMap(e)
		s := a.script(entry["url"])
		for _, f := range asList(entry["functions"]) {
			fn := asMap(f)
			acc := s.fn(fn["name"])
			for _, r := range asList(fn["ranges"]) {
				rg := asMap(r)
				key := coverageRange{start: asInt(rg["startOffset"]), end: asInt(rg["endOffset"])}
				count := asInt(rg["count"])
				if i, ok := acc.index[key]; ok {
					acc.ranges[i].count += count
					continue
				}
				acc.index[key] = len(acc.ranges)
				acc.ranges = append(acc.ranges, coverageRange{start: key.start, end: key.end, count: count})
			}
		}
	}
}

func (a *Accumulator) FormatAccumulated() map[string]any {
	scripts := []any{}
	for _, s := range a.scripts {
		functions := []any{}
		for _, f := range s.functions {
			ranges := []any{}
			for _, r := range f.ranges {
				ranges = append(ranges, map[string]any{"startOffset": r.start, "endOffset": r.end, "count": r.count})
			}
			functions = append(functions, map[string]any{"name": f.name, "ranges": ranges})
		}
		scripts = append(scripts, map[string]any{"url": s.url, "functions": functions})
	}
	return map[string]any{"scripts": scripts}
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

func TakePreciseCoverage(cdp Sender, scriptMap map[string]string) (map[string]any, error) {
	raw, err := cdp.Send("Profiler.takePreciseCoverage", map[string]any{})
	if err != nil {
		return nil, err
	}
	return formatCoverage(raw, scriptMap), nil
}

func Stop(cdp Sender) error {
	_, _ = cdp.Send("Profiler.stopPreciseCoverage", map[string]any{})
	if _, err := cdp.Send("Profiler.stop", map[string]any{}); err != nil {
		return err
	}
	_, _ = cdp.Send("Profiler.disable", map[string]any{})
	return nil
}
