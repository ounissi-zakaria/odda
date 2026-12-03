package browser

import (
	"sort"
	"strconv"

	"github.com/ounissi-zakaria/odda/internal/dynamic"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

func sortInts(s []int) { sort.Ints(s) }

func formatFloat(f float64) string { return pyjson.FormatFloat(f) }

func normalize(v any) any {
	switch x := v.(type) {
	case float64:
		if x == float64(int64(x)) && x < 1e15 && x > -1e15 {
			return int(x)
		}
	case []any:
		for i := range x {
			x[i] = normalize(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = normalize(x[k])
		}
	}
	return v
}

func (in *instance) listEventListeners(tabID int) ([]map[string]any, error) {
	if _, err := in.requireReadyTab(tabID); err != nil {
		return nil, err
	}
	cdp, err := in.getCDPSession(tabID)
	if err != nil {
		return nil, err
	}
	scriptMap := in.scriptMapSnapshot(tabID)
	listeners := []map[string]any{}
	for _, target := range []struct{ tag, expr string }{{"window", "window"}, {"document", "document"}} {
		ref, err := cdp.Send("Runtime.evaluate", map[string]any{"expression": target.expr, "includeCommandLineAPI": true})
		if err != nil {
			return nil, err
		}
		result, _ := ref["result"].(map[string]any)
		objectID, _ := result["objectId"].(string)
		if objectID == "" {
			continue
		}
		resp, err := cdp.Send("DOMDebugger.getEventListeners", map[string]any{"objectId": objectID})
		if err != nil {
			return nil, err
		}
		raw, _ := resp["listeners"].([]any)
		for _, l := range raw {
			lm, _ := l.(map[string]any)
			typ, _ := lm["type"].(string)
			var scriptURL any
			if id, ok := lm["scriptId"].(string); ok {
				scriptURL, ok = scriptMap[id]
				if !ok {
					scriptURL = nil
				}
			}
			listeners = append(listeners, map[string]any{
				"type": typ, "element_tag": target.tag,
				"line_number": normalize(lm["lineNumber"]), "column_number": normalize(lm["columnNumber"]),
				"script_url": scriptURL,
			})
		}
	}
	return listeners, nil
}

func cookieMap(c Cookie) map[string]any {
	m := map[string]any{
		"name": c.Name, "value": c.Value, "domain": c.Domain, "path": c.Path,
		"expires": c.Expires, "httpOnly": c.HTTPOnly, "secure": c.Secure, "sameSite": c.SameSite,
	}
	if c.PartitionKey != "" {
		m["partitionKey"] = c.PartitionKey
	}
	return m
}

func cookieFromMap(m map[string]any) Cookie {
	str := func(k string) string {
		s, _ := m[k].(string)
		return s
	}
	c := Cookie{
		Name: str("name"), Value: str("value"), Domain: str("domain"), Path: str("path"),
		SameSite: str("sameSite"), PartitionKey: str("partitionKey"), URL: str("url"),
	}
	switch x := normalize(m["expires"]).(type) {
	case int:
		c.Expires = float64(x)
	case float64:
		c.Expires = x
	}
	b, _ := m["httpOnly"].(bool)
	c.HTTPOnly = b
	b, _ = m["secure"].(bool)
	c.Secure = b
	return c
}

type cookieKey struct{ name, domain, path string }

func (in *instance) cookieSet() (map[cookieKey]bool, error) {
	cookies, err := in.ctx.Cookies()
	if err != nil {
		return nil, err
	}
	set := map[cookieKey]bool{}
	for _, c := range cookies {
		set[cookieKey{c.Name, c.Domain, c.Path}] = true
	}
	return set, nil
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (in *instance) cookiesList(url string) ([]map[string]any, error) {
	var cookies []Cookie
	var err error
	if url != "" {
		cookies, err = in.ctx.Cookies(url)
	} else {
		cookies, err = in.ctx.Cookies()
	}
	if err != nil {
		return nil, errs.Browser("Failed to list cookies: %s", err)
	}
	out := []map[string]any{}
	for _, c := range cookies {
		out = append(out, cookieMap(c))
	}
	return out, nil
}

func (in *instance) cookiesClear(name, domain, path *string) (map[string]any, error) {
	before, err := in.cookieSet()
	if err != nil {
		return nil, errs.Browser("Failed to clear cookies: %s", err)
	}
	if err := in.ctx.ClearCookies(ClearCookiesOptions{Name: derefString(name), Domain: derefString(domain), Path: derefString(path)}); err != nil {
		return nil, errs.Browser("Failed to clear cookies: %s", err)
	}
	after, err := in.cookieSet()
	if err != nil {
		return nil, errs.Browser("Failed to clear cookies: %s", err)
	}
	cleared := 0
	for k := range before {
		if !after[k] {
			cleared++
		}
	}
	return map[string]any{"cleared": cleared}, nil
}

func (in *instance) cookiesSet(cookies []map[string]any) (map[string]any, error) {
	converted := make([]Cookie, 0, len(cookies))
	for _, c := range cookies {
		converted = append(converted, cookieFromMap(c))
	}
	if err := in.ctx.AddCookies(converted); err != nil {
		return nil, errs.Browser("Failed to set cookies: %s", err)
	}
	return map[string]any{"set": len(cookies)}, nil
}

// See ADR-0005.
func (in *instance) coverageStart(tabID int) (map[string]any, error) {
	if _, err := in.requireReadyTab(tabID); err != nil {
		return nil, err
	}
	in.mu.Lock()
	recording := in.coverageRecording[tabID]
	in.mu.Unlock()
	if recording {
		return nil, errs.Browser("Tab %d is already recording coverage.", tabID)
	}
	cdp, err := in.getCDPSession(tabID)
	if err != nil {
		return nil, err
	}
	if err := dynamic.Start(cdp); err != nil {
		return nil, err
	}
	in.mu.Lock()
	in.coverageAccumulators[tabID] = dynamic.NewAccumulator()
	in.coverageRecording[tabID] = true
	in.mu.Unlock()
	return map[string]any{"status": "recording"}, nil
}

// See ADR-0005.
func (in *instance) coverageSnapshot(tabID int) (map[string]any, error) {
	if _, err := in.requireReadyTab(tabID); err != nil {
		return nil, err
	}
	in.mu.Lock()
	recording, acc := in.coverageRecording[tabID], in.coverageAccumulators[tabID]
	in.mu.Unlock()
	if !recording {
		return nil, errs.Browser("Tab %d is not recording coverage.", tabID)
	}
	cdp, err := in.getCDPSession(tabID)
	if err != nil {
		return nil, err
	}
	delta, err := dynamic.TakePreciseCoverage(cdp, in.scriptMapSnapshot(tabID))
	if err != nil {
		return nil, err
	}
	if acc != nil {
		acc.MergeDelta(delta)
	}
	return delta, nil
}

// See ADR-0005.
func (in *instance) coverageStop(tabID int) (map[string]any, error) {
	if _, err := in.requireReadyTab(tabID); err != nil {
		return nil, err
	}
	in.mu.Lock()
	recording, acc := in.coverageRecording[tabID], in.coverageAccumulators[tabID]
	delete(in.coverageAccumulators, tabID)
	in.mu.Unlock()
	if !recording {
		return nil, errs.Browser("Tab %d is not recording coverage.", tabID)
	}
	cdp, err := in.getCDPSession(tabID)
	if err != nil {
		return nil, err
	}
	delta, err := dynamic.TakePreciseCoverage(cdp, in.scriptMapSnapshot(tabID))
	if err != nil {
		return nil, err
	}
	if acc == nil {
		acc = dynamic.NewAccumulator()
	}
	acc.MergeDelta(delta)
	if err := dynamic.Stop(cdp); err != nil {
		return nil, err
	}
	in.mu.Lock()
	delete(in.coverageRecording, tabID)
	in.mu.Unlock()
	return acc.FormatAccumulated(), nil
}

func (in *instance) evalRows(tabID int, expr string) []any {
	result, err := in.evalJS(tabID, expr, 0)
	if err != nil || result == nil {
		return nil
	}
	rows, _ := normalize(result).([]any)
	return rows
}

// See ADR-0004.
func (in *instance) wrapDump(tabID int, name string) ([]map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, r := range in.evalRows(tabID, "typeof window.__oddaWrap === 'undefined' ? [] : window.__oddaWrap") {
		row, ok := r.(map[string]any)
		if !ok {
			continue
		}
		if name != "" {
			w, _ := row["wrap"].(string)
			if w != name {
				continue
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// See ADR-0004.
func (in *instance) wrapClear(tabID int) (map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	prev, _ := in.evalJS(tabID, "typeof window.__oddaWrap === 'undefined' ? 0 : window.__oddaWrap.length", 0)
	if _, err := in.evalJS(tabID, "window.__oddaWrap = []", 0); err != nil {
		return nil, err
	}
	count := 0
	if n, ok := normalize(prev).(int); ok {
		count = n
	}
	return map[string]any{"status": "cleared", "count": count}, nil
}

// See ADR-0004.
func (in *instance) logpointAdd(tabID int, url string, line, col int, expr string) (map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	cdp, err := in.getCDPSession(tabID)
	if err != nil {
		return nil, err
	}
	in.mu.Lock()
	registry := in.logpoints[tabID]
	for _, lp := range registry {
		if lp.url == url && lp.line == line && lp.col == col {
			in.mu.Unlock()
			return nil, errs.Browser("A logpoint already exists at %s:%d:%d (id=%s); remove it first.", url, line, col, lp.id)
		}
	}
	in.logpointCounter++
	lpID := "lp-" + strconv.Itoa(in.logpointCounter)
	in.mu.Unlock()
	result, err := dynamic.Add(cdp, lpID, url, line, col, expr, in.scriptMapSnapshot(tabID))
	if err != nil {
		return nil, err
	}
	cdpID, _ := result["cdp_id"].(string)
	in.mu.Lock()
	in.logpoints[tabID] = append(in.logpoints[tabID], logpoint{id: lpID, cdpID: cdpID, url: url, line: line, col: col, expr: expr})
	in.mu.Unlock()
	return result, nil
}

func (in *instance) logpointList(tabID int) ([]map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	out := []map[string]any{}
	for _, lp := range in.logpoints[tabID] {
		out = append(out, map[string]any{"id": lp.id, "url": lp.url, "line": lp.line, "col": lp.col, "expr": lp.expr})
	}
	return out, nil
}

// See ADR-0004.
func (in *instance) logpointDump(tabID int) ([]map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, r := range in.evalRows(tabID, "typeof window.__oddaLogpoint === 'undefined' ? [] : window.__oddaLogpoint") {
		if row, ok := r.(map[string]any); ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func (in *instance) logpointClear(tabID int) (map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	prev, _ := in.evalJS(tabID, "typeof window.__oddaLogpoint === 'undefined' ? 0 : window.__oddaLogpoint.length", 0)
	if _, err := in.evalJS(tabID, "window.__oddaLogpoint = []", 0); err != nil {
		return nil, err
	}
	count := 0
	if n, ok := normalize(prev).(int); ok {
		count = n
	}
	return map[string]any{"status": "cleared", "count": count}, nil
}

func (in *instance) logpointRemove(tabID int, lpID string) (map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	in.mu.Lock()
	registry := in.logpoints[tabID]
	var entry *logpoint
	for i := range registry {
		if registry[i].id == lpID {
			entry = &registry[i]
			break
		}
	}
	if entry == nil {
		in.mu.Unlock()
		return nil, errs.Browser("Logpoint %s not found in tab %d.", lpID, tabID)
	}
	cdpID := entry.cdpID
	in.mu.Unlock()
	cdp, err := in.getCDPSession(tabID)
	if err != nil {
		return nil, err
	}
	if cdpID != "" {
		_, _ = dynamic.RemoveBreakpoint(cdp, cdpID)
	}
	in.mu.Lock()
	kept := in.logpoints[tabID][:0:0]
	for _, lp := range in.logpoints[tabID] {
		if lp.id != lpID {
			kept = append(kept, lp)
		}
	}
	in.logpoints[tabID] = kept
	in.mu.Unlock()
	return map[string]any{"status": "removed", "id": lpID}, nil
}
