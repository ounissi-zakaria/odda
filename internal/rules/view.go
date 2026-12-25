// See ADR-0035, ADR-0043, ADR-0049.
package rules

import (
	"errors"
	"fmt"

	"github.com/dop251/goja"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/gojabind"
	"github.com/ounissi-zakaria/odda/internal/scanner"
)

func (e *env) accessor(o *goja.Object, name string, get func() goja.Value) {
	o.DefineAccessorProperty(name, e.rt.ToValue(func(goja.FunctionCall) goja.Value { return get() }), nil, goja.FLAG_FALSE, goja.FLAG_TRUE)
}

func (e *env) notStored(err error) {
	var nse *scanner.NotStoredError
	if errors.As(err, &nse) {
		e.throw("FileNotFoundError", fmt.Sprintf("no such file or directory: '%s'", nse.Path))
	}
	panic(e.rt.NewGoError(err))
}

func (e *env) nullOr(v string) goja.Value {
	if v == "" {
		return goja.Null()
	}
	return e.rt.ToValue(v)
}

func (e *env) ptr(s *string) goja.Value {
	if s == nil {
		return goja.Null()
	}
	return e.rt.ToValue(*s)
}

func (e *env) intPtr(i *int) goja.Value {
	if i == nil {
		return goja.Null()
	}
	return e.rt.ToValue(*i)
}

func (e *env) floatPtr(f *float64) goja.Value {
	if f == nil {
		return goja.Null()
	}
	return e.rt.ToValue(*f)
}

func (e *env) optString(s string, present bool) goja.Value {
	if !present {
		return goja.Null()
	}
	return e.rt.ToValue(s)
}

func (e *env) optInt(i int, present bool) goja.Value {
	if !present {
		return goja.Null()
	}
	return e.rt.ToValue(i)
}

func (e *env) pairs(pairs []scanner.Pair) goja.Value {
	out := make([]any, len(pairs))
	for i, p := range pairs {
		out[i] = e.rt.NewArray(e.rt.ToValue(p.Name), e.rt.ToValue(p.Value))
	}
	return e.rt.NewArray(out...)
}

func (e *env) buildView(v *scanner.FlowView) *goja.Object {
	rt := e.rt
	o := rt.NewObject()
	o.Set("record", e.recordObject(v.RawRecord(), v.NoteRecord))
	o.Set("dataset_facet", func(goja.FunctionCall) goja.Value {
		f := v.DatasetFacet()
		return rt.NewArray(rt.ToValue(f.Method), rt.ToValue(f.Scheme), rt.ToValue(f.Host), rt.ToValue(f.Port), rt.ToValue(f.Path),
			e.optString(f.BrowserID, f.HasBrowser), e.optInt(f.StatusCode, f.HasStatus), e.optString(f.Error, f.HasError),
			rt.ToValue(f.Suffix), e.optString(f.Headers, f.HasHeaders))
	})
	e.accessor(o, "request", func() goja.Value {
		s, err := v.Request()
		if err != nil {
			e.notStored(err)
		}
		return rt.ToValue(s)
	})
	e.accessor(o, "request_method", func() goja.Value {
		s, err := v.RequestMethod()
		if err != nil {
			e.notStored(err)
		}
		return e.nullOr(s)
	})
	e.accessor(o, "request_path", func() goja.Value {
		s, err := v.RequestPath()
		if err != nil {
			e.notStored(err)
		}
		return e.nullOr(s)
	})
	e.accessor(o, "request_query", func() goja.Value {
		pairs, err := v.RequestQuery()
		if err != nil {
			e.notStored(err)
		}
		return e.pairs(pairs)
	})
	e.accessor(o, "request_headers", func() goja.Value {
		pairs, err := v.RequestHeaders()
		if err != nil {
			e.notStored(err)
		}
		return e.pairs(pairs)
	})
	e.accessor(o, "response_headers", func() goja.Value {
		s, err := v.ResponseHeaders()
		if err != nil {
			e.notStored(err)
		}
		return rt.ToValue(s)
	})
	e.accessor(o, "body", func() goja.Value {
		s, err := v.Body()
		if err != nil {
			var nse *scanner.NotStoredError
			if errors.As(err, &nse) && nse.Path == "" {
				return goja.Null()
			}
			e.notStored(err)
		}
		return rt.ToValue(s)
	})
	e.accessor(o, "body_bytes", func() goja.Value {
		b, err := v.BodyBytes()
		if err != nil {
			var nse *scanner.NotStoredError
			if errors.As(err, &nse) && nse.Path == "" {
				return goja.Null()
			}
			e.notStored(err)
		}
		return gojabind.Uint8Array(rt, b)
	})
	e.accessor(o, "content_type", func() goja.Value {
		s, err := v.ContentType()
		if err != nil {
			e.notStored(err)
		}
		return e.nullOr(s)
	})
	e.accessor(o, "is_browser", func() goja.Value { return rt.ToValue(v.IsBrowser()) })
	o.Set("find_flows", func(call goja.FunctionCall) goja.Value {
		host, path, status := "", "", (*int)(nil)
		if filter := call.Argument(0); !goja.IsUndefined(filter) && !goja.IsNull(filter) {
			obj, ok := filter.(*goja.Object)
			if !ok {
				e.typeError("find_flows: expected a filter object")
			}
			host, _ = asString(obj.Get("host"))
			path, _ = asString(obj.Get("path"))
			if code := obj.Get("status_code"); code != nil && !goja.IsUndefined(code) && !goja.IsNull(code) {
				v := int(code.ToInteger())
				status = &v
			}
		}
		recs := v.FindFlows(host, path, status)
		out := make([]any, len(recs))
		for i := range recs {
			out[i] = e.recordObject(recs[i], func(string) {})
		}
		return rt.NewArray(out...)
	})
	return o
}

func (e *env) recordObject(rec flowstore.Record, note func(string)) *goja.Object {
	rt := e.rt
	record := rt.NewObject()
	for _, field := range []struct {
		name string
		get  func() goja.Value
	}{
		{"id", func() goja.Value { note("id"); return rt.ToValue(rec.ID) }},
		{"ts", func() goja.Value { note("ts"); return e.nullOr(rec.TS) }},
		{"method", func() goja.Value { note("method"); return rt.ToValue(rec.Method) }},
		{"scheme", func() goja.Value { note("scheme"); return rt.ToValue(rec.Scheme) }},
		{"host", func() goja.Value { note("host"); return rt.ToValue(rec.Host) }},
		{"port", func() goja.Value { note("port"); return rt.ToValue(rec.Port) }},
		{"path", func() goja.Value { note("path"); return rt.ToValue(rec.Path) }},
		{"browser_id", func() goja.Value { note("browser_id"); return e.ptr(rec.BrowserID) }},
		{"status_code", func() goja.Value { note("status_code"); return e.intPtr(rec.StatusCode) }},
		{"total_duration_ms", func() goja.Value { note("total_duration_ms"); return e.floatPtr(rec.TotalDuration) }},
		{"body_file", func() goja.Value { note("body_file"); return e.ptr(rec.BodyFile) }},
		{"body_sha256", func() goja.Value { note("body_sha256"); return e.ptr(rec.BodySHA256) }},
		{"error", func() goja.Value { note("error"); return e.ptr(rec.Error) }},
		{"ws", func() goja.Value { note("ws"); return rt.ToValue(rec.WS) }},
	} {
		e.accessor(record, field.name, field.get)
	}
	return record
}

func (e *env) buildSpans(bodySpans [][]scanner.Span) goja.Value {
	out := make([]any, len(bodySpans))
	for i, row := range bodySpans {
		if row == nil {
			out[i] = goja.Null()
			continue
		}
		inner := make([]any, len(row))
		for j, span := range row {
			inner[j] = e.rt.NewArray(e.rt.ToValue(span.Start), e.rt.ToValue(span.End))
		}
		out[i] = e.rt.NewArray(inner...)
	}
	return e.rt.NewArray(out...)
}

func (e *env) findings(result goja.Value, rule *scanner.Rule, flowID string) ([]scanner.Finding, error) {
	items, ok := result.Export().([]any)
	if !ok {
		return nil, fmt.Errorf("scan returned %s, not an array of findings", jsTypeName(result))
	}
	out := make([]scanner.Finding, 0, len(items))
	for index, item := range items {
		doc, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("scan finding %d is not an object", index)
		}
		finding := scanner.Finding{RuleID: rule.ID, FlowID: flowID, Severity: rule.Severity, Title: rule.Title, Refs: rule.Refs}
		var err error
		if finding.RuleID, err = strField(doc, "rule_id", finding.RuleID); err != nil {
			return nil, fmt.Errorf("scan finding %d: %w", index, err)
		}
		if finding.FlowID, err = strField(doc, "flow_id", finding.FlowID); err != nil {
			return nil, fmt.Errorf("scan finding %d: %w", index, err)
		}
		if finding.Title, err = strField(doc, "title", finding.Title); err != nil {
			return nil, fmt.Errorf("scan finding %d: %w", index, err)
		}
		if sev, present := doc["severity"]; present {
			s, ok := sev.(string)
			if !ok || scanner.Severity(s).Rank() < 0 {
				return nil, fmt.Errorf("scan finding %d: severity must be one of info, low, medium, high, critical", index)
			}
			finding.Severity = scanner.Severity(s)
		}
		if refs, present := doc["refs"]; present && refs != nil {
			if finding.Refs, err = strSlice(refs); err != nil {
				return nil, fmt.Errorf("scan finding %d: refs must be an array of strings", index)
			}
		}
		list, ok := doc["evidence"].([]any)
		if !ok {
			return nil, fmt.Errorf("scan finding %d is missing an evidence array", index)
		}
		for _, ev := range list {
			m, ok := ev.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("scan finding %d: evidence entries must be objects", index)
			}
			where, _ := m["where"].(string)
			detail, _ := m["detail"].(string)
			offset, ok := toInt(m["offset"])
			if !ok {
				return nil, fmt.Errorf("scan finding %d: evidence offset must be an integer", index)
			}
			finding.Evidence = append(finding.Evidence, scanner.Evidence{Where: where, Offset: offset, Detail: detail})
		}
		out = append(out, finding)
	}
	return out, nil
}

func strField(doc map[string]any, key, fallback string) (string, error) {
	v, present := doc[key]
	if !present || v == nil {
		return fallback, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("'%s' must be a string", key)
	}
	return s, nil
}

func strSlice(v any) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("not an array")
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("not a string")
		}
		out = append(out, s)
	}
	return out, nil
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int64:
		return int(n), true
	case int:
		return n, true
	case float64:
		return int(n), true
	}
	return 0, false
}
