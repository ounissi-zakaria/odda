package scanner

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/andybalholm/cascadia"

	"github.com/ounissi-zakaria/odda/internal/ast"
)

// See ADR-0035.
type Severity string

const (
	Info     Severity = "info"
	Low      Severity = "low"
	Medium   Severity = "medium"
	High     Severity = "high"
	Critical Severity = "critical"
)

var severities = []Severity{Info, Low, Medium, High, Critical}

func (s Severity) Rank() int {
	for i, level := range severities {
		if s == level {
			return i
		}
	}
	return -1
}

type Evidence struct {
	Where  string
	Offset int
	Detail string
}

type Finding struct {
	RuleID   string
	FlowID   string
	Host     string
	Path     string
	Severity Severity
	Title    string
	Evidence []Evidence
	Refs     []string
}

type Span struct {
	Start int
	End   int
}

type ASTMatcher struct {
	Query   string
	Capture string
	Pattern string
}

type DOMMatcher struct {
	Selector  string
	Attribute string
	Pattern   string
}

type JSONMatcher struct {
	Path    string
	Pattern string
}

type Rule struct {
	ID       string
	Severity Severity
	Title    string
	Refs     []string

	Schemes            []string
	Statuses           []int
	ContentTypes       []string
	BrowserOnly        bool
	RequestBrowserOnly bool

	Body           []string
	Headers        []string
	RequestQuery   []string
	RequestHeaders []string
	AST            []ASTMatcher
	DOM            []DOMMatcher
	JSON           []JSONMatcher
	Scan           func(view *FlowView, bodySpans [][]Span) ([]Finding, error)
	Serial         any
	BodyCorpus     []string
	Compiled       CompiledPatterns
	OnClose        func()

	mu       sync.Mutex
	compiled *compiledRule
}

type CompiledPatterns struct {
	Body, Headers, RequestQuery, RequestHeaders, BodyCorpus []*Pattern
}

type compiledRule struct {
	body       []*Pattern
	headers    []*Pattern
	query      []*Pattern
	reqHeaders []*Pattern
	corpus     []*Pattern
	ast        []compiledAST
	dom        []compiledDOM
	json       []compiledJSON
	matches    bool
}

type compiledAST struct {
	q       *ast.Query
	capture string
	re      *Pattern
}

type compiledDOM struct {
	sel       cascadia.Selector
	attribute string
	re        *Pattern
}

type compiledJSON struct {
	path []jsonStep
	re   *Pattern
}

type jsonStep struct {
	name     string
	index    int
	isIdx    bool
	wildcard bool
}

func (r *Rule) Compile() error {
	return r.ensureCompiled()
}

func (r *Rule) ensureCompiled() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.compiled != nil {
		return nil
	}
	c, err := r.compile()
	if err != nil {
		return err
	}
	r.compiled = c
	return nil
}

func (r *Rule) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.compiled != nil {
		for _, m := range r.compiled.ast {
			m.q.Close()
		}
		r.compiled = nil
	}
	if r.OnClose != nil {
		r.OnClose()
	}
}

func (r *Rule) compile() (*compiledRule, error) {
	if r.Severity.Rank() < 0 {
		return nil, fmt.Errorf("rule %q: severity must be one of info, low, medium, high, critical", r.ID)
	}
	c := &compiledRule{}
	compile := func(dst *[]*Pattern, src []string, multiline bool) error {
		for _, p := range src {
			pat, err := compilePattern(p, multiline)
			if err != nil {
				return fmt.Errorf("rule %q: %w", r.ID, err)
			}
			*dst = append(*dst, pat)
		}
		return nil
	}
	for _, step := range []struct {
		dst       *[]*Pattern
		src       []string
		multiline bool
	}{
		{&c.body, r.Body, true}, {&c.headers, r.Headers, true}, {&c.query, r.RequestQuery, true},
		{&c.reqHeaders, r.RequestHeaders, true}, {&c.corpus, r.BodyCorpus, false},
	} {
		if err := compile(step.dst, step.src, step.multiline); err != nil {
			return nil, err
		}
	}
	c.body = append(c.body, r.Compiled.Body...)
	c.headers = append(c.headers, r.Compiled.Headers...)
	c.query = append(c.query, r.Compiled.RequestQuery...)
	c.reqHeaders = append(c.reqHeaders, r.Compiled.RequestHeaders...)
	c.corpus = append(c.corpus, r.Compiled.BodyCorpus...)
	for _, m := range r.AST {
		cm := compiledAST{capture: m.Capture}
		q, err := ast.NewQuery(ast.Javascript, m.Query)
		if err != nil {
			return nil, closeCompiled(c, fmt.Errorf("rule %q: %w", r.ID, err))
		}
		cm.q = q
		if m.Pattern != "" {
			if cm.re, err = compilePattern(m.Pattern, false); err != nil {
				q.Close()
				return nil, closeCompiled(c, fmt.Errorf("rule %q: %w", r.ID, err))
			}
		}
		c.ast = append(c.ast, cm)
	}
	for _, m := range r.DOM {
		cm := compiledDOM{attribute: m.Attribute}
		sel, err := cascadia.Compile(m.Selector)
		if err != nil {
			return nil, closeCompiled(c, fmt.Errorf("rule %q: invalid selector %q: %v", r.ID, m.Selector, err))
		}
		cm.sel = sel
		if m.Pattern != "" {
			if cm.re, err = compilePattern(m.Pattern, false); err != nil {
				return nil, closeCompiled(c, fmt.Errorf("rule %q: %w", r.ID, err))
			}
		}
		c.dom = append(c.dom, cm)
	}
	for _, m := range r.JSON {
		steps, err := parseJSONPath(m.Path)
		if err != nil {
			return nil, closeCompiled(c, fmt.Errorf("rule %q: invalid json path %q: %v", r.ID, m.Path, err))
		}
		cm := compiledJSON{path: steps}
		if m.Pattern != "" {
			re, err := compilePattern(m.Pattern, false)
			if err != nil {
				return nil, closeCompiled(c, fmt.Errorf("rule %q: %w", r.ID, err))
			}
			cm.re = re
		}
		c.json = append(c.json, cm)
	}
	c.matches = len(c.body)+len(c.headers)+len(c.query)+len(c.reqHeaders)+len(c.ast)+len(c.dom)+len(c.json) > 0
	return c, nil
}

func closeCompiled(c *compiledRule, err error) error {
	for _, m := range c.ast {
		m.q.Close()
	}
	return err
}

func parseJSONPath(path string) ([]jsonStep, error) {
	path = strings.TrimPrefix(strings.TrimSpace(path), "$")
	var steps []jsonStep
	for i := 0; i < len(path); {
		switch path[i] {
		case '.':
			i++
		case '[':
			end := strings.IndexByte(path[i:], ']')
			if end < 0 {
				return nil, errors.New("unterminated [")
			}
			inner := path[i+1 : i+end]
			switch {
			case inner == "*":
				steps = append(steps, jsonStep{isIdx: true, wildcard: true})
			case len(inner) >= 2 && (inner[0] == '\'' || inner[0] == '"') && inner[len(inner)-1] == inner[0]:
				steps = append(steps, jsonStep{name: inner[1 : len(inner)-1]})
			default:
				n, err := atoi(inner)
				if err != nil {
					return nil, fmt.Errorf("bad index %q", inner)
				}
				steps = append(steps, jsonStep{index: n, isIdx: true})
			}
			i += end + 1
		default:
			j := i
			for j < len(path) && path[j] != '.' && path[j] != '[' {
				j++
			}
			steps = append(steps, jsonStep{name: path[i:j]})
			i = j
		}
	}
	if len(steps) == 0 {
		return nil, errors.New("empty path")
	}
	return steps, nil
}

func atoi(s string) (int, error) {
	n := 0
	if s == "" {
		return 0, errors.New("empty")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, nil
}

func (c *compiledRule) structural() bool {
	return len(c.ast)+len(c.dom)+len(c.json) > 0
}
