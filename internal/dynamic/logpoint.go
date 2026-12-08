// See ADR-0004.
package dynamic

import (
	"fmt"
	"strings"

	"github.com/ounissi-zakaria/odda/internal/ast"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

type Sender interface {
	Send(method string, params map[string]any) (map[string]any, error)
}

type LogpointAddOptions struct {
	URL          string
	Line         int
	Col          int
	Expr         string
	When         string
	IncludeStack bool
}

func BuildCondition(lpID string, opts LogpointAddOptions) string {
	meta := dumps(pyjson.Obj{
		{Key: "logpoint", Value: lpID}, {Key: "url", Value: opts.URL},
		{Key: "line", Value: opts.Line}, {Key: "col", Value: opts.Col},
	})
	var b strings.Builder
	b.WriteString("(function(){\n")
	if strings.TrimSpace(opts.When) != "" {
		b.WriteString("  try { if (!(" + opts.When + ")) return false; } catch (__whenErr) { return false; }\n")
	}
	b.WriteString("  var __oddaMeta = " + meta + ";\n")
	b.WriteString("  __oddaMeta.ts = Date.now();\n")
	b.WriteString("  try {\n")
	b.WriteString("    var v = (" + opts.Expr + ");\n")
	b.WriteString("    __oddaMeta.value = window.__oddaSerialize\n")
	b.WriteString("      ? window.__oddaSerialize(v, 0, new Set())\n")
	b.WriteString("      : v;\n")
	b.WriteString("    __oddaMeta.error = null;\n")
	b.WriteString("  } catch (e) {\n")
	b.WriteString("    __oddaMeta.value = null;\n")
	b.WriteString("    __oddaMeta.error = String(e);\n")
	b.WriteString("  }\n")
	if opts.IncludeStack {
		b.WriteString("  try { __oddaMeta.stack = window.__oddaStack ? window.__oddaStack(8) : []; } catch (stErr) {}\n")
	}
	b.WriteString("  try { window.__oddaLogpointPush(__oddaMeta); } catch (pushErr) {}\n")
	b.WriteString("  return false;\n")
	b.WriteString("})()")
	return b.String()
}

func URLMatchesScriptMap(url string, scriptMap map[string]ScriptInfo) bool {
	if url == "" {
		return false
	}
	for _, info := range scriptMap {
		if info.URL != "" && info.URL == url {
			return true
		}
	}
	return false
}

func Add(cdp Sender, lpID string, opts LogpointAddOptions, scriptMap map[string]ScriptInfo) (map[string]any, error) {
	if err := ast.ValidateExpression(opts.Expr); err != nil {
		return nil, errs.Param("expr: %s", err.Error())
	}
	if strings.TrimSpace(opts.When) != "" {
		if err := ast.ValidateExpression(opts.When); err != nil {
			return nil, errs.Param("when: %s", err.Error())
		}
	}
	resp, err := cdp.Send("Debugger.setBreakpointByUrl", map[string]any{
		"url": opts.URL, "lineNumber": opts.Line, "columnNumber": opts.Col,
		"condition": BuildCondition(lpID, opts),
	})
	if err != nil {
		return nil, err
	}
	cdpID, _ := resp["breakpointId"].(string)
	result := map[string]any{
		"status": "planted", "id": lpID, "cdp_id": cdpID, "url": opts.URL, "line": opts.Line, "col": opts.Col, "expr": opts.Expr,
	}
	if strings.TrimSpace(opts.When) != "" {
		result["when"] = opts.When
	}
	if locations, ok := resp["locations"].([]any); ok && len(locations) > 0 {
		resolved := make([]map[string]any, 0, len(locations))
		for _, loc := range locations {
			lm := asMap(loc)
			sid, _ := lm["scriptId"].(string)
			entry := map[string]any{
				"script_id": sid,
				"line":      asInt(lm["lineNumber"]),
				"col":       asInt(lm["columnNumber"]),
			}
			if info, exists := scriptMap[sid]; exists && info.URL != "" {
				entry["url"] = info.URL
			}
			resolved = append(resolved, entry)
		}
		result["resolved_locations"] = resolved
	}
	if !URLMatchesScriptMap(opts.URL, scriptMap) {
		suggestions := SuggestScriptURLs(opts.URL, scriptMap)
		warn := "No loaded script matches url " + pyjson.Repr(opts.URL) + "; the logpoint will " +
			"not record until a script at that URL is loaded."
		if len(suggestions) > 0 {
			warn += " Loaded candidates: " + strings.Join(suggestions, ", ")
			result["suggestions"] = suggestions
		}
		result["warning"] = warn
	} else if locations, ok := resp["locations"].([]any); ok && len(locations) == 0 {
		result["warning"] = fmt.Sprintf("No breakable code at line %d col %d in the loaded script at %s; "+
			"the logpoint cannot record there.", opts.Line, opts.Col, pyjson.Repr(opts.URL))
	}
	return result, nil
}

func RemoveLogpoint(cdp Sender, cdpID string) (map[string]any, error) {
	if _, err := cdp.Send("Debugger.removeBreakpoint", map[string]any{"breakpointId": cdpID}); err != nil {
		return nil, err
	}
	return map[string]any{"status": "removed", "cdp_id": cdpID}, nil
}
