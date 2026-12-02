package ast

import (
	"bytes"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	sitter "github.com/tree-sitter/go-tree-sitter"
)

const expressionPlaceholder = "EXPR"

var (
	linkQueriesOnce sync.Once
	linkQuery       *Query
	linkQueriesErr  error
)

func linkQueries() (*Query, error) {
	linkQueriesOnce.Do(func() {
		linkQuery, linkQueriesErr = NewQuery(Javascript, "[(assignment_expression) (call_expression) (string)] @m")
	})
	return linkQuery, linkQueriesErr
}

func JSLinks(src []byte) []string {
	q, err := linkQueries()
	if err != nil {
		return nil
	}
	source := src
	if isProbablyHTML(source) {
		if inline := extractInlineJS(source); inline != nil {
			source = inline
		}
	}
	tree, err := Parse(Javascript, source)
	if err != nil {
		return nil
	}
	defer tree.Close()
	seen := map[string]struct{}{}
	var out []string
	qc := sitter.NewQueryCursor()
	defer qc.Close()
	matches := qc.Matches(q.q, tree.RootNode(), source)
	for {
		m := matches.Next()
		if m == nil {
			return out
		}
		for _, c := range m.Captures {
			node := c.Node
			for _, candidate := range nodeLinks(jsNode{&node, source}) {
				if !acceptLink(candidate) {
					continue
				}
				if _, dup := seen[candidate]; dup {
					continue
				}
				seen[candidate] = struct{}{}
				out = append(out, candidate)
			}
		}
	}
}

type jsNode struct {
	n   *sitter.Node
	src []byte
}

func (j jsNode) valid() bool { return j.n != nil }

func (j jsNode) content() string {
	if j.n == nil {
		return ""
	}
	return string(j.src[j.n.StartByte():j.n.EndByte()])
}

func (j jsNode) kind() string {
	if j.n == nil {
		return ""
	}
	return j.n.Kind()
}

func (j jsNode) field(name string) jsNode {
	if j.n == nil {
		return jsNode{src: j.src}
	}
	return jsNode{j.n.ChildByFieldName(name), j.src}
}

func (j jsNode) namedChild(i uint) jsNode {
	if j.n == nil {
		return jsNode{src: j.src}
	}
	return jsNode{j.n.NamedChild(i), j.src}
}

func (j jsNode) raw() string { return dequote(j.content()) }

func (j jsNode) collapsed() string {
	switch j.kind() {
	case "binary_expression":
		return j.field("left").collapsed() + j.field("right").collapsed()
	case "string":
		return j.raw()
	default:
		if !j.valid() {
			return ""
		}
		return expressionPlaceholder
	}
}

func (j jsNode) isStringy() bool {
	if j.kind() == "string" {
		return true
	}
	c := j.content()
	if c == "" {
		return false
	}
	switch c[0] {
	case '"', '\'', '`':
		return true
	}
	return false
}

func dequote(in string) string { return strings.Trim(in, "'\"`") }

func nodeLinks(n jsNode) []string {
	var out []string
	add := func(u string, ok bool) {
		if ok {
			out = append(out, DecodeString(u))
		}
	}
	switch n.kind() {
	case "assignment_expression":
		add(matchLocationAssignment(n))
	case "call_expression":
		add(matchXHR(n))
		add(matchJQuery(n))
		add(matchLocationReplace(n))
		add(matchWindowOpen(n))
		add(matchFetch(n))
		add(matchOtherCall(n))
	case "string":
		add(matchStringLiteral(n))
	}
	return out
}

func acceptLink(u string) bool {
	if u == "" {
		return false
	}
	lower := strings.ToLower(u)
	for _, scheme := range []string{"data:", "tel:", "about:", "javascript:"} {
		if strings.HasPrefix(lower, scheme) {
			return false
		}
	}
	var letters strings.Builder
	for i := 0; i < len(u); i++ {
		if c := u[i]; c == '-' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
			letters.WriteByte(c)
		}
	}
	if strings.ReplaceAll(letters.String(), expressionPlaceholder, "") == "" {
		return false
	}
	if parsed, err := url.Parse(u); err == nil && parsed.Hostname() == "www.w3.org" {
		return false
	}
	return true
}

func matchLocationAssignment(n jsNode) (string, bool) {
	left, right := n.field("left"), n.field("right")
	name := left.content()
	interesting := name == "location" || name == "this.url" || name == "this._url" || name == "this.baseUrl" ||
		strings.HasSuffix(name, ".href") || strings.HasSuffix(name, ".src") || strings.HasSuffix(name, ".location")
	if !interesting || !right.isStringy() {
		return "", false
	}
	return right.collapsed(), true
}

func matchLocationReplace(n jsNode) (string, bool) {
	if !strings.HasSuffix(n.field("function").content(), "location.replace") {
		return "", false
	}
	arg := n.field("arguments").namedChild(0)
	if !arg.isStringy() {
		return "", false
	}
	return arg.collapsed(), true
}

func matchWindowOpen(n jsNode) (string, bool) {
	name := n.field("function").content()
	if name != "window.open" && name != "open" {
		return "", false
	}
	arg := n.field("arguments").namedChild(0)
	if !arg.isStringy() {
		return "", false
	}
	return arg.collapsed(), true
}

func matchFetch(n jsNode) (string, bool) {
	if n.field("function").content() != "fetch" {
		return "", false
	}
	arg := n.field("arguments").namedChild(0)
	if !arg.isStringy() {
		return "", false
	}
	return arg.collapsed(), true
}

func matchOtherCall(n jsNode) (string, bool) {
	arg := n.field("arguments").namedChild(0)
	if !arg.isStringy() {
		return "", false
	}
	u := arg.collapsed()
	if !MaybeURL(u) {
		return "", false
	}
	return u, true
}

func matchStringLiteral(n jsNode) (string, bool) {
	trimmed := n.raw()
	if !MaybeURL(trimmed) {
		return "", false
	}
	return trimmed, true
}

func matchXHR(n jsNode) (string, bool) {
	callName := n.field("function").content()
	if !strings.HasSuffix(callName, ".open") {
		return "", false
	}
	arguments := n.field("arguments")
	switch arguments.namedChild(0).raw() {
	case "GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE":
	default:
		return "", false
	}
	urlArg := arguments.namedChild(1)
	if !urlArg.isStringy() {
		return "", false
	}
	return urlArg.collapsed(), true
}

func matchJQuery(n jsNode) (string, bool) {
	callName := n.field("function").content()
	switch callName {
	case "$.get", "$.post", "$.ajax", "jQuery.get", "jQuery.post", "jQuery.ajax":
	default:
		return "", false
	}
	arguments := n.field("arguments")
	firstArg := arguments.namedChild(0)
	if !firstArg.valid() {
		return "", false
	}
	secondArg := arguments.namedChild(1)
	var settings jsNode
	u := ""
	if firstArg.isStringy() {
		u = firstArg.collapsed()
		if strings.HasSuffix(callName, ".ajax") {
			settings = secondArg
		}
	}
	if firstArg.kind() == "object" {
		settings = firstArg
	}
	if !settings.valid() {
		return u, true
	}
	if u == "" {
		u = objectNode(settings, "url").collapsed()
	}
	return u, true
}

func objectNode(obj jsNode, key string) jsNode {
	if obj.kind() != "object" {
		return jsNode{src: obj.src}
	}
	for i := uint(0); i < obj.n.NamedChildCount(); i++ {
		pair := obj.namedChild(i)
		if pair.kind() != "pair" || pair.field("key").raw() != key {
			continue
		}
		return pair.field("value")
	}
	return jsNode{src: obj.src}
}

var fileExtensions = map[string]bool{
	"js": true, "css": true, "html": true, "htm": true, "xhtml": true, "xlsx": true,
	"xls": true, "docx": true, "doc": true, "pdf": true, "rss": true, "xml": true,
	"php": true, "phtml": true, "asp": true, "aspx": true, "asmx": true, "ashx": true,
	"cgi": true, "pl": true, "rb": true, "py": true, "do": true, "jsp": true,
	"jspa": true, "json": true, "jsonp": true, "txt": true,
}

func MaybeURL(in string) bool {
	if !strings.ContainsAny(in, "/?.") {
		return false
	}
	if strings.ContainsAny(in, " ()!<>'\"`{}^$,") {
		return false
	}
	if strings.HasPrefix(in, "/") {
		return true
	}
	u, err := url.Parse(in)
	if err != nil {
		return false
	}
	if u.Scheme != "" {
		s := strings.ToLower(u.Scheme)
		if s != "http" && s != "https" {
			return false
		}
	}
	if len(strings.Split(u.Hostname(), ".")) > 1 {
		return true
	}
	for _, vv := range u.Query() {
		if len(vv) > 0 && len(vv[0]) > 0 {
			return true
		}
	}
	if !strings.ContainsAny(u.Path, ".") {
		return false
	}
	parts := strings.Split(u.Path, ".")
	return fileExtensions[parts[len(parts)-1]]
}

type escapeItemType int

type escapeItem struct {
	typ escapeItemType
	val string
}

const (
	itemString escapeItemType = iota
	itemSingleEscape
	itemHexEscape
	itemOctalEscape
	itemUnicodeEscape
	itemCodepointEscape
)

func (i escapeItem) String() string {
	switch i.typ {
	case itemString:
		return i.val
	case itemSingleEscape:
		switch i.val {
		case "b":
			return "\b"
		case "f":
			return "\f"
		case "n":
			return "\n"
		case "r":
			return "\r"
		case "t":
			return "\t"
		case "v":
			return "\v"
		}
		return i.val
	case itemHexEscape, itemUnicodeEscape, itemCodepointEscape:
		return string(rune(parseBase(i.val, 16)))
	case itemOctalEscape:
		return string(rune(parseBase(i.val, 8)))
	default:
		return i.val
	}
}

func parseBase(s string, base int) int64 {
	n, err := strconv.ParseInt(s, base, 0)
	if err != nil {
		return -1
	}
	return n
}

type stringLexer struct {
	str   string
	start int
	pos   int
	items []escapeItem
	done  bool
}

func (s *stringLexer) next() rune {
	if s.pos >= len(s.str) {
		s.done = true
		return -1
	}
	r, l := utf8.DecodeRuneInString(s.str[s.pos:])
	s.pos += l
	return r
}

func (s *stringLexer) backup() {
	if s.done || s.pos <= 0 {
		return
	}
	_, l := utf8.DecodeLastRuneInString(s.str[:s.pos])
	s.pos -= l
}

func (s *stringLexer) peek() rune {
	r := s.next()
	s.backup()
	return r
}

func (s *stringLexer) emit(t escapeItemType) {
	s.items = append(s.items, escapeItem{typ: t, val: s.str[s.start:s.pos]})
	s.start = s.pos
}

func (s *stringLexer) ignore() { s.start = s.pos }

func (s *stringLexer) accept(valid string) bool {
	if strings.ContainsRune(valid, s.next()) {
		return true
	}
	s.backup()
	return false
}

func (s *stringLexer) acceptN(valid string, n int) bool {
	count := 0
	for i := 0; i < n; i++ {
		if s.accept(valid) {
			count++
		}
	}
	return count == n
}

func (s *stringLexer) acceptUntil(r rune) {
	for s.next() != r && !s.done {
	}
	s.backup()
}

func (s *stringLexer) acceptRun(valid string) {
	for strings.ContainsRune(valid, s.next()) {
	}
	s.backup()
}

func DecodeString(in string) string {
	l := &stringLexer{str: dequote(in)}
	const validHex = "0123456789abcdefABCDEF"
	for !l.done {
		l.acceptUntil('\\')
		l.emit(itemString)
		if l.done {
			break
		}
		l.next()
		l.ignore()
		switch l.next() {
		case 'b', 'f', 'n', 'r', 't', 'v', '\'', '"', '\\':
			l.emit(itemSingleEscape)
		case '0':
			if !unicode.IsDigit(l.peek()) {
				l.emit(itemSingleEscape)
				continue
			}
			l.acceptRun("01234567")
			l.emit(itemOctalEscape)
		case 'x':
			l.ignore()
			if l.acceptN(validHex, 2) {
				l.emit(itemHexEscape)
			}
		case 'u':
			l.ignore()
			if l.accept("{") {
				l.ignore()
				l.acceptRun(validHex)
				l.emit(itemCodepointEscape)
				if l.accept("}") {
					l.ignore()
				}
			}
			if l.acceptN(validHex, 4) {
				l.emit(itemUnicodeEscape)
			}
		}
	}
	var out strings.Builder
	for _, item := range l.items {
		out.WriteString(item.String())
	}
	return out.String()
}

func isProbablyHTML(source []byte) bool {
	for _, b := range source {
		if unicode.IsSpace(rune(b)) {
			continue
		}
		return b == '<'
	}
	return false
}

func extractInlineJS(source []byte) []byte {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(source))
	if err != nil {
		return nil
	}
	var inline []byte
	doc.Find("script").Each(func(_ int, s *goquery.Selection) {
		inline = append(inline, s.Text()+"\n"...)
	})
	if len(inline) == 0 {
		return source
	}
	return inline
}
