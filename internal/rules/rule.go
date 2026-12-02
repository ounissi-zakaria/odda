// See ADR-0036, ADR-0049.
package rules

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/dop251/goja"

	"github.com/ounissi-zakaria/odda/internal/scanner"
)

var ruleKeys = map[string]bool{
	"id": true, "severity": true, "title": true, "refs": true,
	"body_patterns": true, "header_patterns": true, "request_query_patterns": true, "request_header_patterns": true,
	"ast": true, "dom": true, "json": true,
	"schemes": true, "statuses": true, "content_types": true, "browser_only": true, "request_browser_only": true,
	"body_corpus": true, "scan": true,
}

func buildRules(e *env) (rules []*scanner.Rule, err error) {
	defer func() {
		if r := recover(); r != nil {
			rules, err = nil, recovered(r)
		}
	}()
	s := e.slot
	rules = make([]*scanner.Rule, 0, len(e.ruleObjs))
	for i, obj := range e.ruleObjs {
		if obj == nil {
			v := e.rt.Get("RULES").(*goja.Object).Get(strconv.Itoa(i))
			return nil, fmt.Errorf("Rule slot '%s' RULES[%d] is a %s, not a Rule", s.name, i, jsTypeName(v))
		}
		for _, key := range obj.Keys() {
			if !ruleKeys[key] {
				return nil, fmt.Errorf("Failed to load rule slot '%s': TypeError: Rule.__init__() got an unexpected keyword argument '%s'", s.name, key)
			}
		}
		rule, err := e.buildRule(obj)
		if err != nil {
			return nil, fmt.Errorf("Failed to load rule slot '%s': %s", s.name, err.Error())
		}
		sev, _ := asString(obj.Get("severity"))
		if scanner.Severity(sev).Rank() < 0 {
			return nil, fmt.Errorf("Rule slot '%s' rule '%s' severity must be a Severity (info/low/medium/high/critical) — use a Severity member, e.g. Severity.MEDIUM, or \"medium\"", s.name, rule.ID)
		}
		rule.Severity = scanner.Severity(sev)
		if err := rule.Compile(); err != nil {
			return nil, fmt.Errorf("Failed to load rule slot '%s': %s", s.name, err.Error())
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func jsTypeName(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) {
		return "undefined"
	}
	if goja.IsNull(v) {
		return "null"
	}
	if o, ok := v.(*goja.Object); ok {
		switch o.ClassName() {
		case "Array":
			return "Array"
		case "Function":
			return "Function"
		}
		return "Object"
	}
	switch v.Export().(type) {
	case bool:
		return "boolean"
	case string:
		return "string"
	case int64, float64:
		return "number"
	}
	return v.String()
}

func (e *env) buildRule(obj *goja.Object) (*scanner.Rule, error) {
	rule := &scanner.Rule{Serial: e.slot}
	id, err := e.str(obj, "id", true)
	if err != nil {
		return nil, err
	}
	rule.ID = id
	if rule.Title, err = e.str(obj, "title", true); err != nil {
		return nil, err
	}
	if rule.Refs, err = e.strList(obj, "refs"); err != nil {
		return nil, err
	}
	if rule.Schemes, err = e.strList(obj, "schemes"); err != nil {
		return nil, err
	}
	if rule.ContentTypes, err = e.strList(obj, "content_types"); err != nil {
		return nil, err
	}
	if rule.Statuses, err = e.intList(obj, "statuses"); err != nil {
		return nil, err
	}
	if rule.BrowserOnly, err = e.boolField(obj, "browser_only"); err != nil {
		return nil, err
	}
	if rule.RequestBrowserOnly, err = e.boolField(obj, "request_browser_only"); err != nil {
		return nil, err
	}
	for _, field := range []struct {
		name string
		dst  *[]*scanner.Pattern
	}{
		{"body_patterns", &rule.Compiled.Body}, {"header_patterns", &rule.Compiled.Headers},
		{"request_query_patterns", &rule.Compiled.RequestQuery}, {"request_header_patterns", &rule.Compiled.RequestHeaders},
	} {
		if *field.dst, err = e.patternList(obj, field.name, true); err != nil {
			return nil, err
		}
	}
	if rule.Compiled.BodyCorpus, err = e.patternList(obj, "body_corpus", false); err != nil {
		return nil, err
	}
	if rule.AST, err = e.astMatchers(obj); err != nil {
		return nil, err
	}
	if rule.DOM, err = e.domMatchers(obj); err != nil {
		return nil, err
	}
	if rule.JSON, err = e.jsonMatchers(obj); err != nil {
		return nil, err
	}
	return rule, nil
}

func (e *env) field(obj *goja.Object, name string) (goja.Value, bool) {
	v := obj.Get(name)
	if v == nil || goja.IsUndefined(v) {
		return nil, false
	}
	return v, true
}

func ruleLabel(obj *goja.Object) string {
	if id, ok := asString(obj.Get("id")); ok {
		return id
	}
	return "undefined"
}

func (e *env) str(obj *goja.Object, name string, required bool) (string, error) {
	v, ok := e.field(obj, name)
	if !ok {
		if required {
			return "", fmt.Errorf("TypeError: Rule.__init__() missing 1 required positional argument: '%s'", name)
		}
		return "", nil
	}
	s, ok := asString(v)
	if !ok {
		return "", fmt.Errorf("TypeError: rule '%s': '%s' must be a string", ruleLabel(obj), name)
	}
	return s, nil
}

func (e *env) strList(obj *goja.Object, name string) ([]string, error) {
	v, ok := e.field(obj, name)
	if !ok {
		return nil, nil
	}
	items, err := e.arrayItems(obj, v, name)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := asString(item)
		if !ok {
			return nil, fmt.Errorf("TypeError: rule '%s': '%s' must be an array of strings", ruleLabel(obj), name)
		}
		out = append(out, s)
	}
	return out, nil
}

func (e *env) intList(obj *goja.Object, name string) ([]int, error) {
	v, ok := e.field(obj, name)
	if !ok {
		return nil, nil
	}
	items, err := e.arrayItems(obj, v, name)
	if err != nil {
		return nil, err
	}
	out := make([]int, 0, len(items))
	for _, item := range items {
		var f float64
		if err := e.rt.ExportTo(item, &f); err != nil {
			return nil, fmt.Errorf("TypeError: rule '%s': '%s' must be an array of integers", ruleLabel(obj), name)
		}
		out = append(out, int(f))
	}
	return out, nil
}

func (e *env) boolField(obj *goja.Object, name string) (bool, error) {
	v, ok := e.field(obj, name)
	if !ok {
		return false, nil
	}
	b, ok := v.Export().(bool)
	if !ok {
		return false, fmt.Errorf("TypeError: rule '%s': '%s' must be a boolean", ruleLabel(obj), name)
	}
	return b, nil
}

func arrayLen(o *goja.Object) int { return int(o.Get("length").ToInteger()) }

func (e *env) arrayItems(obj *goja.Object, v goja.Value, name string) ([]goja.Value, error) {
	o, ok := v.(*goja.Object)
	if !ok || o.ClassName() != "Array" {
		return nil, fmt.Errorf("TypeError: rule '%s': '%s' must be an array", ruleLabel(obj), name)
	}
	n := arrayLen(o)
	items := make([]goja.Value, 0, n)
	for i := 0; i < n; i++ {
		items = append(items, o.Get(strconv.Itoa(i)))
	}
	return items, nil
}

func (e *env) patternList(obj *goja.Object, name string, multiline bool) ([]*scanner.Pattern, error) {
	v, ok := e.field(obj, name)
	if !ok {
		return nil, nil
	}
	items, err := e.arrayItems(obj, v, name)
	if err != nil {
		return nil, err
	}
	out := make([]*scanner.Pattern, 0, len(items))
	for _, item := range items {
		var p *scanner.Pattern
		if o, ok := item.(*goja.Object); ok {
			if p = e.pats[o]; p == nil {
				return nil, fmt.Errorf("TypeError: rule '%s': '%s' entries must be pattern strings or compile_pattern() results", ruleLabel(obj), name)
			}
		} else if src, ok := asString(item); ok {
			if p, err = e.slot.compile(src, multiline); err != nil {
				return nil, err
			}
		} else {
			return nil, fmt.Errorf("TypeError: rule '%s': '%s' entries must be pattern strings or compile_pattern() results", ruleLabel(obj), name)
		}
		out = append(out, p)
	}
	return out, nil
}

func (s *Slot) compile(src string, multiline bool) (*scanner.Pattern, error) {
	if !multiline {
		p, err := scanner.CompilePattern(src)
		if err != nil {
			return nil, fmt.Errorf("re.error: %s", err.Error())
		}
		return p, nil
	}
	p, err := scanner.CompileMultiline(src)
	if err != nil {
		return nil, fmt.Errorf("re.error: %s", err.Error())
	}
	return p, nil
}

func (e *env) matcherObjects(obj *goja.Object, name string) ([]*goja.Object, error) {
	v, ok := e.field(obj, name)
	if !ok {
		return nil, nil
	}
	items, err := e.arrayItems(obj, v, name)
	if err != nil {
		return nil, err
	}
	out := make([]*goja.Object, 0, len(items))
	for _, item := range items {
		o, ok := item.(*goja.Object)
		if !ok || o.ClassName() != "Object" {
			return nil, fmt.Errorf("TypeError: rule '%s': '%s' entries must be objects", ruleLabel(obj), name)
		}
		out = append(out, o)
	}
	return out, nil
}

func (e *env) matcherPattern(obj *goja.Object, name string) (string, error) {
	v, ok := e.field(obj, name)
	if !ok {
		return "", nil
	}
	s, ok := asString(v)
	if !ok {
		return "", fmt.Errorf("TypeError: matcher '%s' must be a pattern string", name)
	}
	return s, nil
}

func (e *env) astMatchers(obj *goja.Object) ([]scanner.ASTMatcher, error) {
	objects, err := e.matcherObjects(obj, "ast")
	if err != nil {
		return nil, err
	}
	out := make([]scanner.ASTMatcher, 0, len(objects))
	for _, m := range objects {
		query, err := e.str(m, "query", true)
		if err != nil {
			return nil, err
		}
		capture, err := e.str(m, "capture", false)
		if err != nil {
			return nil, err
		}
		pattern, err := e.matcherPattern(m, "pattern")
		if err != nil {
			return nil, err
		}
		out = append(out, scanner.ASTMatcher{Query: query, Capture: capture, Pattern: pattern})
	}
	return out, nil
}

func (e *env) domMatchers(obj *goja.Object) ([]scanner.DOMMatcher, error) {
	objects, err := e.matcherObjects(obj, "dom")
	if err != nil {
		return nil, err
	}
	out := make([]scanner.DOMMatcher, 0, len(objects))
	for _, m := range objects {
		selector, err := e.str(m, "selector", true)
		if err != nil {
			return nil, err
		}
		attribute, err := e.str(m, "attribute", false)
		if err != nil {
			return nil, err
		}
		pattern, err := e.matcherPattern(m, "pattern")
		if err != nil {
			return nil, err
		}
		out = append(out, scanner.DOMMatcher{Selector: selector, Attribute: attribute, Pattern: pattern})
	}
	return out, nil
}

func (e *env) jsonMatchers(obj *goja.Object) ([]scanner.JSONMatcher, error) {
	objects, err := e.matcherObjects(obj, "json")
	if err != nil {
		return nil, err
	}
	out := make([]scanner.JSONMatcher, 0, len(objects))
	for _, m := range objects {
		path, err := e.str(m, "path", true)
		if err != nil {
			return nil, err
		}
		pattern, err := e.matcherPattern(m, "pattern")
		if err != nil {
			return nil, err
		}
		out = append(out, scanner.JSONMatcher{Path: strings.TrimPrefix(path, "$"), Pattern: pattern})
	}
	return out, nil
}
