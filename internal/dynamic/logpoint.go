// See ADR-0004.
package dynamic

import (
	"fmt"
	"strings"

	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

type Sender interface {
	Send(method string, params map[string]any) (map[string]any, error)
}

func BuildCondition(lpID, url string, line, col int, expr string) string {
	meta := dumps(pyjson.Obj{
		{Key: "logpoint", Value: lpID}, {Key: "url", Value: url},
		{Key: "line", Value: line}, {Key: "col", Value: col},
	})
	return "(function(){\n" +
		"  var __oddaMeta = " + meta + ";\n" +
		"  try {\n" +
		"    var v = (" + expr + ");\n" +
		"    __oddaMeta.value = window.__oddaSerialize\n" +
		"      ? window.__oddaSerialize(v, 0, new Set())\n" +
		"      : v;\n" +
		"    __oddaMeta.error = null;\n" +
		"  } catch (e) {\n" +
		"    __oddaMeta.value = null;\n" +
		"    __oddaMeta.error = String(e);\n" +
		"  }\n" +
		"  try { window.__oddaLogpointPush(__oddaMeta); } catch (pushErr) {}\n" +
		"  return false;\n" +
		"})()"
}

func URLMatchesScriptMap(url string, scriptMap map[string]string) bool {
	if url == "" {
		return false
	}
	for _, scriptURL := range scriptMap {
		if scriptURL == "" {
			continue
		}
		if scriptURL == url || strings.HasSuffix(scriptURL, "/"+url) {
			return true
		}
	}
	return false
}

func Add(cdp Sender, lpID, url string, line, col int, expr string, scriptMap map[string]string) (map[string]any, error) {
	resp, err := cdp.Send("Debugger.setBreakpointByUrl", map[string]any{
		"url": url, "lineNumber": line, "columnNumber": col, "condition": BuildCondition(lpID, url, line, col, expr),
	})
	if err != nil {
		return nil, err
	}
	cdpID, _ := resp["breakpointId"].(string)
	result := map[string]any{
		"status": "planted", "id": lpID, "cdp_id": cdpID, "url": url, "line": line, "col": col, "expr": expr,
	}
	if !URLMatchesScriptMap(url, scriptMap) {
		result["warning"] = "No loaded script matches url " + pyjson.Repr(url) + "; the logpoint will " +
			"not record until a script at that URL is loaded."
	} else if locations, ok := resp["locations"].([]any); ok && len(locations) == 0 {
		result["warning"] = fmt.Sprintf("No breakable code at line %d col %d in the loaded script at %s; "+
			"the logpoint cannot record there.", line, col, pyjson.Repr(url))
	}
	return result, nil
}

func RemoveBreakpoint(cdp Sender, cdpID string) (map[string]any, error) {
	if _, err := cdp.Send("Debugger.removeBreakpoint", map[string]any{"breakpointId": cdpID}); err != nil {
		return nil, err
	}
	return map[string]any{"status": "removed", "cdp_id": cdpID}, nil
}
