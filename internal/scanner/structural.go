package scanner

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"

	"github.com/ounissi-zakaria/odda/internal/ast"
)

// See ADR-0052.
const (
	modeJS   = "js"
	modeHTML = "html"
	modeJSON = "json"
)

var jsMimes = map[string]bool{
	"text/javascript": true, "application/javascript": true, "application/x-javascript": true,
	"text/jscript": true, "application/ecmascript": true, "text/ecmascript": true, "module": true,
}

var genericMimes = map[string]bool{"": true, "text/plain": true, "application/octet-stream": true, "binary/octet-stream": true}

func bodyMode(mime, suffix string) string {
	base := strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	switch {
	case base == "text/html" || base == "application/xhtml+xml":
		return modeHTML
	case jsMimes[base]:
		return modeJS
	case base == "application/json" || base == "text/json" || strings.HasSuffix(base, "+json"):
		return modeJSON
	case !genericMimes[base]:
		return ""
	}
	switch strings.ToLower(suffix) {
	case ".js", ".mjs", ".cjs":
		return modeJS
	case ".html", ".htm":
		return modeHTML
	case ".json":
		return modeJSON
	}
	return ""
}

type parsedScript struct {
	tree *ast.Tree
	base int
}

type structuralInput struct {
	text    string
	off     *offsets
	scripts []parsedScript
	dom     *goquery.Document
	json    any
	jsonOK  bool
}

func prepareStructural(mode, text string) (*structuralInput, error) {
	in := &structuralInput{text: text, off: newOffsets(text)}
	var err error
	switch mode {
	case modeJS:
		var tree *ast.Tree
		if tree, err = ast.Parse(ast.Javascript, []byte(text)); err == nil {
			in.scripts = []parsedScript{{tree: tree}}
		}
	case modeHTML:
		if err = in.parseScripts(text); err == nil {
			in.dom, err = goquery.NewDocumentFromReader(strings.NewReader(text))
		}
	case modeJSON:
		dec := json.NewDecoder(strings.NewReader(text))
		dec.UseNumber()
		in.jsonOK = dec.Decode(&in.json) == nil
	}
	if err != nil {
		in.close()
		return nil, err
	}
	return in, nil
}

func (in *structuralInput) parseScripts(text string) error {
	for _, span := range ast.ScriptSpans([]byte(text)) {
		tree, err := ast.Parse(ast.Javascript, []byte(text[span.Start:span.End]))
		if err != nil {
			return err
		}
		in.scripts = append(in.scripts, parsedScript{tree: tree, base: span.Start})
	}
	return nil
}

func (in *structuralInput) close() {
	for _, s := range in.scripts {
		s.tree.Close()
	}
}

func (in *structuralInput) evidence(c *compiledRule) ([]Evidence, error) {
	var out []Evidence
	for _, m := range c.ast {
		for _, s := range in.scripts {
			for _, match := range m.q.Matches(s.tree) {
				for _, cap := range match.Captures {
					if m.capture != "" && cap.Name != m.capture {
						continue
					}
					hit, err := filterMatch(m.re, cap.Text)
					if err != nil {
						return nil, err
					}
					if hit {
						out = append(out, Evidence{Where: responseBody, Offset: in.off.toRune(s.base + cap.Start), Detail: clipRunes(cap.Text, evidenceDetailMax)})
					}
				}
			}
		}
	}
	if in.dom != nil {
		for _, m := range c.dom {
			for i, node := range m.sel.MatchAll(in.dom.Nodes[0]) {
				detail, ok := domDetail(node, m.attribute)
				if !ok {
					continue
				}
				hit, err := filterMatch(m.re, detail)
				if err != nil {
					return nil, err
				}
				if hit {
					out = append(out, Evidence{Where: "response_dom", Offset: i, Detail: clipRunes(detail, evidenceDetailMax)})
				}
			}
		}
	}
	if in.jsonOK {
		for _, m := range c.json {
			for i, h := range resolveJSONPath(in.json, m.path) {
				text := jsonScalar(h.value)
				hit, err := filterMatch(m.re, text)
				if err != nil {
					return nil, err
				}
				if hit {
					out = append(out, Evidence{Where: "response_json", Offset: i, Detail: clipRunes(h.path+" = "+text, evidenceDetailMax)})
				}
			}
		}
	}
	return out, nil
}

func filterMatch(re *Pattern, text string) (bool, error) {
	if re == nil {
		return true, nil
	}
	found, err := re.Search(text)
	if err != nil {
		return false, matchErr(err)
	}
	return found != nil, nil
}

func domDetail(node *html.Node, attribute string) (string, bool) {
	sel := &goquery.Selection{Nodes: []*html.Node{node}}
	if attribute != "" {
		return sel.Attr(attribute)
	}
	return strings.TrimSpace(sel.Text()), true
}

type jsonHit struct {
	path  string
	value any
}

func resolveJSONPath(root any, steps []jsonStep) []jsonHit {
	current := []jsonHit{{path: "$", value: root}}
	for _, step := range steps {
		var next []jsonHit
		for _, cur := range current {
			switch {
			case step.isIdx && step.wildcard:
				switch v := cur.value.(type) {
				case []any:
					for i, item := range v {
						next = append(next, jsonHit{path: fmt.Sprintf("%s[%d]", cur.path, i), value: item})
					}
				case map[string]any:
					for _, key := range sortedKeys(v) {
						next = append(next, jsonHit{path: cur.path + "." + key, value: v[key]})
					}
				}
			case step.isIdx:
				if arr, ok := cur.value.([]any); ok && step.index >= 0 && step.index < len(arr) {
					next = append(next, jsonHit{path: fmt.Sprintf("%s[%d]", cur.path, step.index), value: arr[step.index]})
				}
			default:
				if obj, ok := cur.value.(map[string]any); ok {
					if val, ok := obj[step.name]; ok {
						next = append(next, jsonHit{path: cur.path + "." + step.name, value: val})
					}
				}
			}
		}
		current = next
	}
	return current
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func jsonScalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return "null"
	case []any, map[string]any:
		return ""
	}
	return ""
}
