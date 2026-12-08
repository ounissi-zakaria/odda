package browser

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ounissi-zakaria/odda/internal/dynamic"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

const maxHistoryRecords = 5000

type DumpOptions struct {
	Filter         string
	Limit          int
	Tail           int
	Offset         int
	AllNavigations bool
	Summary        bool
}

type recordSpec struct {
	windowVar    string
	filterKey    string
	summaryKey   string
	storageKey   string
	resetKind    string
	clearExpr    string
	includeStats bool
	storeMap     func(*instance) map[int]*recordStore
}

var (
	wrapRecordSpec = recordSpec{
		windowVar:    "__oddaWrap",
		filterKey:    "wrap",
		summaryKey:   "by_wrap",
		storageKey:   "__odda_hist_wrap",
		resetKind:    "wrap",
		clearExpr:    "window.__oddaWrap = []; window.__oddaWrapByID = {}; if (window.__oddaResetHist) window.__oddaResetHist('wrap')",
		includeStats: true,
		storeMap:     func(in *instance) map[int]*recordStore { return in.wrapHistory },
	}
	logpointRecordSpec = recordSpec{
		windowVar:  "__oddaLogpoint",
		filterKey:  "logpoint",
		summaryKey: "by_logpoint",
		storageKey: "__odda_hist_lp",
		resetKind:  "lp",
		clearExpr:  "window.__oddaLogpoint = []; if (window.__oddaResetHist) window.__oddaResetHist('lp')",
		storeMap:   func(in *instance) map[int]*recordStore { return in.logpointHistory },
	}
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
				if info, exists := scriptMap[id]; exists {
					scriptURL = info.URL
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
func (in *instance) drainDynamicBeforeNavigate(tabID int) {
	in.drainCoverageBeforeNavigate(tabID)
	in.drainPageRecordsBeforeNavigate(tabID)
}

func (in *instance) hasActiveInstrumentation(tabID int) bool {
	in.mu.Lock()
	hasLP := len(in.logpoints[tabID]) > 0
	in.mu.Unlock()
	if hasLP {
		return true
	}
	return len(dynamic.ListWraps(in.dataDir, in.browserID)) > 0
}

func (in *instance) drainPageRecordsBeforeNavigate(tabID int) {
	if !in.hasActiveInstrumentation(tabID) {
		return
	}
	v, err := in.evalJS(tabID, "(() => { var w = Array.isArray(window.__oddaWrap) ? window.__oddaWrap : []; var l = Array.isArray(window.__oddaLogpoint) ? window.__oddaLogpoint : []; if (!w.length && !l.length) return null; return {doc_id: typeof window.__oddaDocID === 'string' ? window.__oddaDocID : '', page_url: location.href, wrap: w, logpoint: l}; })()", 2*time.Second)
	if err != nil || v == nil {
		return
	}
	m, ok := normalize(v).(map[string]any)
	if !ok {
		return
	}
	docID, _ := m["doc_id"].(string)
	pageURL, _ := m["page_url"].(string)
	in.mu.Lock()
	defer in.mu.Unlock()
	if wraps, ok := m["wrap"].([]any); ok {
		for _, item := range wraps {
			if rec, ok := item.(map[string]any); ok {
				in.appendRecordLocked(in.wrapHistory, tabID, docID, pageURL, rec)
			}
		}
	}
	if lps, ok := m["logpoint"].([]any); ok {
		for _, item := range lps {
			if rec, ok := item.(map[string]any); ok {
				in.appendRecordLocked(in.logpointHistory, tabID, docID, pageURL, rec)
			}
		}
	}
}

// See ADR-0005.
func (in *instance) drainCoverageBeforeNavigate(tabID int) {
	in.mu.Lock()
	recording, acc := in.coverageRecording[tabID], in.coverageAccumulators[tabID]
	cdp := in.cdpSessions[tabID]
	in.mu.Unlock()
	if !recording || acc == nil || cdp == nil {
		return
	}
	delta, err := dynamic.TakePreciseCoverage(cdp, in.scriptMapSnapshot(tabID))
	if err != nil || delta == nil {
		return
	}
	delta.CacheExecutedSources(cdp)
	in.mu.Lock()
	if cur := in.coverageAccumulators[tabID]; cur != nil {
		cur.Merge(delta)
	}
	in.mu.Unlock()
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
func (in *instance) coverageSnapshot(tabID int, opts dynamic.CoverageOptions) (map[string]any, error) {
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
	var snapshot *dynamic.Accumulator
	in.mu.Lock()
	if acc != nil {
		acc.Merge(delta)
		if !opts.Delta {
			snapshot = dynamic.NewAccumulator()
			snapshot.Merge(acc)
		}
	}
	in.mu.Unlock()
	if opts.Delta || snapshot == nil {
		return delta.Format(cdp, opts), nil
	}
	return snapshot.Format(cdp, opts), nil
}

// See ADR-0005.
func (in *instance) coverageStop(tabID int, opts dynamic.CoverageOptions) (map[string]any, error) {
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
	acc.Merge(delta)
	formatted := acc.Format(cdp, opts)
	if err := dynamic.Stop(cdp); err != nil {
		return nil, err
	}
	in.mu.Lock()
	delete(in.coverageRecording, tabID)
	in.mu.Unlock()
	return formatted, nil
}

func (in *instance) appendRecordLocked(stores map[int]*recordStore, tabID int, docID, pageURL string, data map[string]any) {
	st := stores[tabID]
	if st == nil {
		st = &recordStore{byID: map[string]int{}}
		stores[tabID] = st
	}
	recID, _ := data["_id"].(string)
	clean := cloneRecord(data, "", false)
	if recID != "" {
		if idx, exists := st.byID[recID]; exists && idx >= 0 && idx < len(st.records) {
			st.records[idx].data = clean
			if pageURL != "" {
				st.records[idx].pageURL = pageURL
			}
			return
		}
	}
	st.records = append(st.records, emittedRecord{docID: docID, pageURL: pageURL, data: clean})
	if len(st.records) > maxHistoryRecords {
		drop := len(st.records) - maxHistoryRecords
		st.records = st.records[drop:]
		for k, idx := range st.byID {
			if idx < drop {
				delete(st.byID, k)
			} else {
				st.byID[k] = idx - drop
			}
		}
	}
	if recID != "" {
		st.byID[recID] = len(st.records) - 1
	}
}

func (in *instance) evalRows(tabID int, expr string) ([]any, error) {
	result, err := in.evalJS(tabID, expr, 0)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, nil
	}
	rows, _ := normalize(result).([]any)
	return rows, nil
}

func cloneRecord(src map[string]any, pageURL string, includePageURL bool) map[string]any {
	dst := make(map[string]any, len(src)+1)
	for k, v := range src {
		if k == "_id" {
			continue
		}
		dst[k] = v
	}
	if includePageURL && pageURL != "" {
		dst["page_url"] = pageURL
	}
	return dst
}

func sliceRows(rows []map[string]any, opts DumpOptions) []map[string]any {
	if opts.Offset > 0 {
		if opts.Offset >= len(rows) {
			return []map[string]any{}
		}
		rows = rows[opts.Offset:]
	}
	if opts.Tail > 0 && opts.Tail < len(rows) {
		rows = rows[len(rows)-opts.Tail:]
	}
	if opts.Limit > 0 && opts.Limit < len(rows) {
		rows = rows[:opts.Limit]
	}
	return rows
}

func (in *instance) readWrapStatus(tabID int) map[string]any {
	v, err := in.evalJS(tabID, "typeof window.__oddaWrapStatus === 'object' && window.__oddaWrapStatus ? window.__oddaWrapStatus : {}", 2*time.Second)
	if err != nil {
		return map[string]any{}
	}
	m, _ := normalize(v).(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func (in *instance) liveAttachWrap(name, script string) map[string]any {
	in.mu.Lock()
	tabIDs := make([]int, 0, len(in.tabs))
	for tid, p := range in.tabs {
		if p != nil && !p.IsClosed() && in.dialogs[tid] == nil {
			tabIDs = append(tabIDs, tid)
		}
	}
	in.mu.Unlock()
	sort.Ints(tabIDs)
	statuses := map[string]any{}
	for _, tid := range tabIDs {
		page, err := in.requireReadyTab(tid)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		v, evalErr := page.EvaluateContext(ctx, "(() => { if (typeof window.__oddaWrapRetry !== 'function') return null; "+script+"\nreturn (window.__oddaWrapStatus && window.__oddaWrapStatus["+pyjson.Repr(name)+"]) || null; })()")
		cancel()
		if evalErr != nil || v == nil {
			continue
		}
		if st, ok := normalize(v).(map[string]any); ok {
			statuses[strconv.Itoa(tid)] = st
		}
	}
	return statuses
}

func (in *instance) mergeSessionStorageHistory(tabID int, spec recordSpec) {
	v, err := in.evalJS(tabID, "(() => { try { if (window.__oddaFlushHist) window.__oddaFlushHist(); return window.sessionStorage.getItem("+pyjson.Repr(spec.storageKey)+") || ''; } catch (e) { return ''; } })()", 2*time.Second)
	if err != nil || v == nil {
		return
	}
	raw, _ := v.(string)
	if raw == "" {
		return
	}
	var items []struct {
		DocID   string         `json:"doc_id"`
		PageURL string         `json:"page_url"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	stores := spec.storeMap(in)
	for _, item := range items {
		if item.Data == nil {
			continue
		}
		data := normalize(item.Data).(map[string]any)
		in.appendRecordLocked(stores, tabID, item.DocID, item.PageURL, data)
	}
}

func (in *instance) mergeCurrentPageHistory(tabID int, spec recordSpec, liveRows []any) {
	if len(liveRows) == 0 {
		return
	}
	docID := ""
	pageURL := ""
	if v, err := in.evalJS(tabID, "({doc_id: typeof window.__oddaDocID === 'string' ? window.__oddaDocID : '', page_url: location.href})", 2*time.Second); err == nil && v != nil {
		if m, ok := normalize(v).(map[string]any); ok {
			docID, _ = m["doc_id"].(string)
			pageURL, _ = m["page_url"].(string)
		}
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	stores := spec.storeMap(in)
	for _, r := range liveRows {
		if row, ok := r.(map[string]any); ok {
			in.appendRecordLocked(stores, tabID, docID, pageURL, row)
		}
	}
}

func (in *instance) dumpRecords(tabID int, spec recordSpec, opts DumpOptions) (any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	liveRows, err := in.evalRows(tabID, "typeof window."+spec.windowVar+" === 'undefined' ? [] : window."+spec.windowVar)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	if opts.AllNavigations {
		in.mergeSessionStorageHistory(tabID, spec)
		in.mergeCurrentPageHistory(tabID, spec, liveRows)
		in.mu.Lock()
		var snapshot []emittedRecord
		if st := spec.storeMap(in)[tabID]; st != nil {
			snapshot = append(snapshot, st.records...)
		}
		in.mu.Unlock()
		for _, rec := range snapshot {
			if opts.Filter != "" {
				key, _ := rec.data[spec.filterKey].(string)
				if key != opts.Filter {
					continue
				}
			}
			out = append(out, cloneRecord(rec.data, rec.pageURL, true))
		}
	} else {
		for _, r := range liveRows {
			row, ok := r.(map[string]any)
			if !ok {
				continue
			}
			if opts.Filter != "" {
				key, _ := row[spec.filterKey].(string)
				if key != opts.Filter {
					continue
				}
			}
			out = append(out, cloneRecord(row, "", false))
		}
	}
	if opts.Summary {
		byKey := map[string]int{}
		for _, r := range out {
			k, _ := r[spec.filterKey].(string)
			byKey[k]++
		}
		res := map[string]any{
			"total":         len(out),
			spec.summaryKey: byKey,
		}
		if spec.includeStats {
			res["status"] = in.readWrapStatus(tabID)
		}
		return res, nil
	}
	return sliceRows(out, opts), nil
}

func (in *instance) clearRecords(tabID int, spec recordSpec) (map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	prev, _ := in.evalJS(tabID, "typeof window."+spec.windowVar+" === 'undefined' ? 0 : window."+spec.windowVar+".length", 0)
	if _, err := in.evalJS(tabID, spec.clearExpr, 0); err != nil {
		return nil, err
	}
	count := 0
	if n, ok := normalize(prev).(int); ok {
		count = n
	}
	in.mu.Lock()
	if st := spec.storeMap(in)[tabID]; st != nil && len(st.records) > count {
		count = len(st.records)
	}
	delete(spec.storeMap(in), tabID)
	in.mu.Unlock()
	return map[string]any{"status": "cleared", "count": count}, nil
}

// See ADR-0004.
func (in *instance) wrapDump(tabID int, opts DumpOptions) (any, error) {
	return in.dumpRecords(tabID, wrapRecordSpec, opts)
}

// See ADR-0004.
func (in *instance) wrapClear(tabID int) (map[string]any, error) {
	return in.clearRecords(tabID, wrapRecordSpec)
}

// See ADR-0004.
func (in *instance) logpointAdd(tabID int, opts dynamic.LogpointAddOptions) (map[string]any, error) {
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
		if lp.url == opts.URL && lp.line == opts.Line && lp.col == opts.Col {
			in.mu.Unlock()
			return nil, errs.Browser("A logpoint already exists at %s:%d:%d (id=%s); remove it first.", opts.URL, opts.Line, opts.Col, lp.id)
		}
	}
	in.logpointCounter++
	lpID := "lp-" + strconv.Itoa(in.logpointCounter)
	in.mu.Unlock()
	result, err := dynamic.Add(cdp, lpID, opts, in.scriptMapSnapshot(tabID))
	if err != nil {
		return nil, err
	}
	cdpID, _ := result["cdp_id"].(string)
	in.mu.Lock()
	in.logpoints[tabID] = append(in.logpoints[tabID], logpoint{
		id: lpID, cdpID: cdpID, url: opts.URL, line: opts.Line, col: opts.Col, expr: opts.Expr, when: opts.When, includeStack: opts.IncludeStack,
	})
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
		row := map[string]any{"id": lp.id, "url": lp.url, "line": lp.line, "col": lp.col, "expr": lp.expr}
		if strings.TrimSpace(lp.when) != "" {
			row["when"] = lp.when
		}
		out = append(out, row)
	}
	return out, nil
}

// See ADR-0004.
func (in *instance) logpointDump(tabID int, opts DumpOptions) (any, error) {
	return in.dumpRecords(tabID, logpointRecordSpec, opts)
}

func (in *instance) logpointClear(tabID int) (map[string]any, error) {
	return in.clearRecords(tabID, logpointRecordSpec)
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
		_, _ = dynamic.RemoveLogpoint(cdp, cdpID)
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

func (in *instance) scriptsList(tabID int, urlFilter string, includeInternal bool) ([]map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	if _, err := in.getCDPSession(tabID); err != nil {
		return nil, err
	}
	return dynamic.ListLoadedScripts(in.scriptMapSnapshot(tabID), urlFilter, includeInternal), nil
}

func (in *instance) scriptSearch(tabID int, opts dynamic.ScriptSearchOptions) ([]map[string]any, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	cdp, err := in.getCDPSession(tabID)
	if err != nil {
		return nil, err
	}
	return dynamic.SearchScripts(cdp, in.scriptMapSnapshot(tabID), opts)
}
