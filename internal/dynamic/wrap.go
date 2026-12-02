// See ADR-0003, ADR-0004.
package dynamic

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

const (
	maxDepth          = 5
	maxArray          = 100
	maxObjectKeys     = 50
	maxString         = 10000
	maxFunctionSource = 1000
)

func wrapUserscriptName(name string) string {
	return WrapUserscriptPrefix + name
}

func wrapMetaPath(dataDir, browserID, userscriptName string) string {
	return filepath.Join(UserscriptsDir(dataDir, browserID), userscriptName, wrapMetaFilename)
}

func buildWrapper(template, name, wrapType, expr string) string {
	metadata := dumps(pyjson.Obj{{Key: "name", Value: name}, {Key: "type", Value: wrapType}, {Key: "expr", Value: expr}})
	out := strings.ReplaceAll(template, "$METADATA$", dumps(metadata))
	out = strings.ReplaceAll(out, "$NAME_JSON$", dumps(name))
	out = strings.ReplaceAll(out, "$EXPR_JSON$", dumps(expr))
	return strings.ReplaceAll(out, "$HELPERS$", helpersJS)
}

func GenerateCallWrapper(name, expr string) string {
	return buildWrapper(callWrapperTemplate, name, "call", expr)
}

func GenerateAccessWrapper(name, expr string) string {
	return buildWrapper(accessWrapperTemplate, name, "access", expr)
}

func writeMeta(dataDir, browserID, userscriptName string, meta pyjson.Obj) error {
	return os.WriteFile(wrapMetaPath(dataDir, browserID, userscriptName), []byte(dumps(meta)), 0o666)
}

func installWrap(dataDir, browserID, name, wrapType, expr string, generator func(string, string) string) (map[string]any, error) {
	usName := wrapUserscriptName(name)
	js := generator(name, expr)
	result, err := Install(dataDir, browserID, usName, js)
	if err != nil {
		return nil, err
	}
	meta := pyjson.Obj{{Key: "name", Value: name}, {Key: "type", Value: wrapType}, {Key: "expr", Value: expr}}
	if err := writeMeta(dataDir, browserID, usName, meta); err != nil {
		return nil, err
	}
	result["name"] = name
	result["type"] = wrapType
	result["expr"] = expr
	result["userscript_name"] = usName
	return result, nil
}

func InstallCall(dataDir, browserID, name, expr string) (map[string]any, error) {
	return installWrap(dataDir, browserID, name, "call", expr, GenerateCallWrapper)
}

func InstallAccess(dataDir, browserID, name, expr string) (map[string]any, error) {
	return installWrap(dataDir, browserID, name, "access", expr, GenerateAccessWrapper)
}

func RemoveWrap(dataDir, browserID, name string) (map[string]any, error) {
	usName := wrapUserscriptName(name)
	result, err := Remove(dataDir, browserID, usName)
	if err != nil {
		return nil, err
	}
	result["name"] = name
	return result, nil
}

func ListWraps(dataDir, browserID string) []map[string]any {
	wraps := []map[string]any{}
	usDir := UserscriptsDir(dataDir, browserID)
	entries, err := os.ReadDir(usDir)
	if err != nil {
		return wraps
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), WrapUserscriptPrefix) {
			continue
		}
		metaPath := filepath.Join(usDir, entry.Name(), wrapMetaFilename)
		data, err := os.ReadFile(metaPath)
		if err != nil {
			continue
		}
		var meta map[string]any
		if err := json.Unmarshal(data, &meta); err != nil {
			continue
		}
		name, ok := meta["name"]
		if !ok {
			name = strings.TrimPrefix(entry.Name(), WrapUserscriptPrefix)
		}
		wraps = append(wraps, map[string]any{"name": name, "type": meta["type"], "expr": meta["expr"]})
	}
	return wraps
}
