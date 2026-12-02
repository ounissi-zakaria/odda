package ast

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"sync"

	sitter "github.com/tree-sitter/go-tree-sitter"
	tsjs "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
)

type Language string

const Javascript Language = "javascript"

var (
	langOnce   sync.Once
	jsLang     *sitter.Language
	langErr    error
	parserPool = make(chan *sitter.Parser, 16)
)

func language(lang Language) (*sitter.Language, error) {
	if lang != Javascript {
		return nil, fmt.Errorf("ast: unsupported language %q", lang)
	}
	langOnce.Do(func() {
		l := sitter.NewLanguage(tsjs.Language())
		p := sitter.NewParser()
		defer p.Close()
		if err := p.SetLanguage(l); err != nil {
			langErr = fmt.Errorf("ast: javascript grammar: %w", err)
			return
		}
		jsLang = l
	})
	if langErr != nil {
		return nil, langErr
	}
	return jsLang, nil
}

func acquireParser() (*sitter.Parser, error) {
	l, err := language(Javascript)
	if err != nil {
		return nil, err
	}
	select {
	case p := <-parserPool:
		return p, nil
	default:
	}
	p := sitter.NewParser()
	if err := p.SetLanguage(l); err != nil {
		p.Close()
		return nil, fmt.Errorf("ast: javascript grammar: %w", err)
	}
	return p, nil
}

func releaseParser(p *sitter.Parser) {
	select {
	case parserPool <- p:
	default:
		p.Close()
	}
}

func Parse(lang Language, src []byte) (*Tree, error) {
	if lang != Javascript {
		return nil, fmt.Errorf("ast: unsupported language %q", lang)
	}
	p, err := acquireParser()
	if err != nil {
		return nil, err
	}
	defer releaseParser(p)
	t := p.Parse(src, nil)
	if t == nil {
		return nil, fmt.Errorf("ast: %s parse cancelled", lang)
	}
	tree := &Tree{tree: t, src: src, lang: lang}
	tree.cleanup = runtime.AddCleanup(tree, func(inner *sitter.Tree) { inner.Close() }, t)
	return tree, nil
}

type Tree struct {
	tree    *sitter.Tree
	src     []byte
	lang    Language
	cleanup runtime.Cleanup
}

func (t *Tree) Close() {
	if t == nil || t.tree == nil {
		return
	}
	t.tree.Close()
	t.tree = nil
	t.cleanup.Stop()
}

func (t *Tree) Source() []byte { return t.src }

func (t *Tree) RootNode() *sitter.Node { return t.tree.RootNode() }

func (t *Tree) HasError() bool { return t.tree.RootNode().HasError() }

type Capture struct {
	Name  string
	Start int
	End   int
	Text  string
}

type Match struct {
	Pattern  int
	Captures []Capture
}

func (t *Tree) Query(q string) ([]Match, error) {
	compiled, err := NewQuery(t.lang, q)
	if err != nil {
		return nil, err
	}
	defer compiled.Close()
	return compiled.Matches(t), nil
}

type Query struct {
	q       *sitter.Query
	names   []string
	cleanup runtime.Cleanup
}

func NewQuery(lang Language, source string) (*Query, error) {
	l, err := language(lang)
	if err != nil {
		return nil, err
	}
	q, qerr := sitter.NewQuery(l, source)
	if qerr != nil {
		return nil, fmt.Errorf("ast: query: %s", qerr.Error())
	}
	wrapped := &Query{q: q, names: q.CaptureNames()}
	wrapped.cleanup = runtime.AddCleanup(wrapped, func(inner *sitter.Query) { inner.Close() }, q)
	return wrapped, nil
}

func (q *Query) Close() {
	if q == nil || q.q == nil {
		return
	}
	q.q.Close()
	q.q = nil
	q.cleanup.Stop()
}

func (q *Query) Matches(t *Tree) []Match {
	if t == nil || t.tree == nil {
		return nil
	}
	return q.MatchesNode(t.tree.RootNode(), t.src)
}

func (q *Query) MatchesNode(root *sitter.Node, src []byte) []Match {
	if q.q == nil || root == nil {
		return nil
	}
	qc := sitter.NewQueryCursor()
	defer qc.Close()
	var out []Match
	matches := qc.Matches(q.q, root, src)
	for {
		m := matches.Next()
		if m == nil {
			return out
		}
		mm := Match{Pattern: int(m.PatternIndex)}
		for _, c := range m.Captures {
			name := q.names[c.Index]
			if strings.HasPrefix(name, "_") {
				continue
			}
			n := c.Node
			mm.Captures = append(mm.Captures, Capture{
				Name:  name,
				Start: int(n.StartByte()),
				End:   int(n.EndByte()),
				Text:  string(src[n.StartByte():n.EndByte()]),
			})
		}
		if len(mm.Captures) > 0 {
			out = append(out, mm)
		}
	}
}

type Span struct {
	Start int
	End   int
}

var (
	scriptOpen  = []byte("<script")
	scriptClose = []byte("</script")
)

func ScriptSpans(html []byte) []Span {
	var out []Span
	lower := bytes.ToLower(html)
	for pos := 0; pos < len(lower); {
		open := bytes.Index(lower[pos:], scriptOpen)
		if open < 0 {
			break
		}
		start := pos + open
		after := start + len(scriptOpen)
		if after >= len(lower) || !isTagBoundary(lower[after]) {
			pos = after
			continue
		}
		attrStart, attrEnd, body, ok := tagEnd(lower, after)
		if !ok {
			break
		}
		closeAt := bytes.Index(lower[body:], scriptClose)
		if closeAt < 0 {
			if !externalScript(lower[attrStart:attrEnd]) {
				out = append(out, Span{Start: body, End: len(lower)})
			}
			break
		}
		closeAt += body
		if !externalScript(lower[attrStart:attrEnd]) {
			out = append(out, Span{Start: body, End: closeAt})
		}
		gt := bytes.IndexByte(lower[closeAt:], '>')
		if gt < 0 {
			break
		}
		pos = closeAt + gt + 1
	}
	return out
}

func isTagBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\f', '>', '/':
		return true
	}
	return false
}

func tagEnd(lower []byte, pos int) (attrStart, attrEnd, body int, ok bool) {
	attrStart = pos
	for pos < len(lower) {
		b := lower[pos]
		if b == '>' {
			return attrStart, pos, pos + 1, true
		}
		if b == '"' || b == '\'' {
			q := bytes.IndexByte(lower[pos+1:], b)
			if q < 0 {
				return 0, 0, 0, false
			}
			pos += q + 2
			continue
		}
		pos++
	}
	return 0, 0, 0, false
}

var jsTypes = map[string]bool{
	"": true, "module": true, "text/javascript": true, "application/javascript": true,
	"application/x-javascript": true, "text/jscript": true, "application/ecmascript": true,
	"text/ecmascript": true,
}

func externalScript(attrs []byte) bool {
	for _, a := range tagAttrs(attrs) {
		switch string(a[0]) {
		case "src":
			return true
		case "type":
			if !jsTypes[strings.ToLower(strings.TrimSpace(string(a[1])))] {
				return true
			}
		}
	}
	return false
}

func tagAttrs(attrs []byte) [][2][]byte {
	var out [][2][]byte
	i := 0
	for i < len(attrs) {
		for i < len(attrs) && isSpace(attrs[i]) {
			i++
		}
		if i >= len(attrs) || attrs[i] == '/' {
			break
		}
		nameStart := i
		for i < len(attrs) && !isSpace(attrs[i]) && attrs[i] != '=' && attrs[i] != '/' {
			i++
		}
		name := attrs[nameStart:i]
		var value []byte
		if i < len(attrs) && attrs[i] == '=' {
			i++
			for i < len(attrs) && isSpace(attrs[i]) {
				i++
			}
			if i < len(attrs) && (attrs[i] == '"' || attrs[i] == '\'') {
				q := attrs[i]
				i++
				vs := i
				for i < len(attrs) && attrs[i] != q {
					i++
				}
				value = attrs[vs:i]
				i++
			} else {
				vs := i
				for i < len(attrs) && !isSpace(attrs[i]) {
					i++
				}
				value = attrs[vs:i]
			}
		}
		out = append(out, [2][]byte{name, value})
	}
	return out
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}
