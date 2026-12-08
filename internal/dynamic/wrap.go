// See ADR-0003, ADR-0004.
package dynamic

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ounissi-zakaria/odda/internal/ast"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

func wrapUserscriptName(name string) string {
	return WrapUserscriptPrefix + name
}

func wrapMetaPath(dataDir, browserID, userscriptName string) string {
	return filepath.Join(UserscriptsDir(dataDir, browserID), userscriptName, wrapMetaFilename)
}

func buildWrapper(template, name, wrapType, expr string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errs.Param("wrap name is empty")
	}
	target, err := ast.ParseTargetExpression(expr)
	if err != nil {
		return "", errs.Param("%s", err.Error())
	}
	metadata := dumps(pyjson.Obj{{Key: "name", Value: name}, {Key: "type", Value: wrapType}, {Key: "expr", Value: expr}})
	out := strings.ReplaceAll(template, "$METADATA$", dumps(metadata))
	out = strings.ReplaceAll(out, "$NAME_JSON$", dumps(name))
	out = strings.ReplaceAll(out, "$OWNER_JSON$", dumps(target.Owner))
	out = strings.ReplaceAll(out, "$PROP_JSON$", dumps(target.Prop))
	return out, nil
}

func GenerateCallWrapper(name, expr string) (string, error) {
	return buildWrapper(callWrapperTemplate, name, "call", expr)
}

func GenerateAccessWrapper(name, expr string) (string, error) {
	return buildWrapper(accessWrapperTemplate, name, "access", expr)
}

func writeMeta(dataDir, browserID, userscriptName string, meta pyjson.Obj) error {
	return os.WriteFile(wrapMetaPath(dataDir, browserID, userscriptName), []byte(dumps(meta)), 0o666)
}

func installWrap(dataDir, browserID, name, wrapType, expr string, generator func(string, string) (string, error)) (map[string]any, string, error) {
	js, err := generator(name, expr)
	if err != nil {
		return nil, "", err
	}
	usName := wrapUserscriptName(name)
	_, existed := os.Stat(filepath.Join(UserscriptsDir(dataDir, browserID), usName))
	result, err := Install(dataDir, browserID, usName, js)
	if err != nil {
		return nil, "", err
	}
	meta := pyjson.Obj{{Key: "name", Value: name}, {Key: "type", Value: wrapType}, {Key: "expr", Value: expr}}
	if err := writeMeta(dataDir, browserID, usName, meta); err != nil {
		return nil, "", err
	}
	out := map[string]any{
		"name": name,
		"type": wrapType,
		"expr": expr,
		"size": result["size"],
	}
	if existed == nil {
		out["replaced"] = true
	}
	return out, js, nil
}

func InstallCall(dataDir, browserID, name, expr string) (map[string]any, string, error) {
	return installWrap(dataDir, browserID, name, "call", expr, GenerateCallWrapper)
}

func InstallAccess(dataDir, browserID, name, expr string) (map[string]any, string, error) {
	return installWrap(dataDir, browserID, name, "access", expr, GenerateAccessWrapper)
}

func RemoveWrap(dataDir, browserID, name string) (map[string]any, error) {
	usName := wrapUserscriptName(name)
	scriptDir := filepath.Join(UserscriptsDir(dataDir, browserID), usName)
	if _, err := os.Stat(scriptDir); err != nil {
		return nil, fmt.Errorf("Wrap '%s' not found", name)
	}
	if _, err := Remove(dataDir, browserID, usName); err != nil {
		return nil, err
	}
	return map[string]any{"name": name, "removed": true}, nil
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
