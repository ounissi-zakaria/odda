package ast

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseAndQueryCaptures(t *testing.T) {
	src := []byte(`var a = 1 + 2; function f(x){return x} const s = "hi";`)
	tree, err := Parse(Javascript, src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if root := tree.RootNode(); root.Kind() != "program" || root.ChildCount() != 3 {
		t.Fatalf("root = %s/%d", root.Kind(), root.ChildCount())
	}
	if tree.HasError() {
		t.Fatal("clean source parsed with errors")
	}
	matches, err := tree.Query("(function_declaration name: (identifier) @name) (_ (string) @str)")
	if err != nil {
		t.Fatal(err)
	}
	want := []Match{
		{Pattern: 0, Captures: []Capture{{Name: "name", Start: 24, End: 25, Text: "f"}}},
		{Pattern: 1, Captures: []Capture{{Name: "str", Start: 49, End: 53, Text: `"hi"`}}},
	}
	if !reflect.DeepEqual(matches, want) {
		t.Fatalf("matches = %#v", matches)
	}
	matches, err = tree.Query("(call_expression function: (identifier) @fn (#match? @fn \"^f$\"))")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("text predicate ignored: %#v", matches)
	}
	matches, err = tree.Query("(identifier) @_id ((identifier) @hit (#eq? @hit \"a\"))")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || len(matches[0].Captures) != 1 || matches[0].Captures[0].Text != "a" {
		t.Fatalf("hidden captures leaked: %#v", matches)
	}
}

func TestParseRecoversFromBrokenSource(t *testing.T) {
	tree, err := Parse(Javascript, []byte("function ({"))
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if !tree.HasError() {
		t.Fatal("expected error nodes")
	}
	matches, err := tree.Query("(ERROR) @err")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || matches[0].Captures[0].Text != "function ({" {
		t.Fatalf("matches = %#v", matches)
	}
}

func TestQueryErrorsAndClose(t *testing.T) {
	if _, err := Parse(Language("cobol"), []byte("x")); err == nil || !strings.Contains(err.Error(), "unsupported language") {
		t.Fatalf("err = %v", err)
	}
	tree, err := Parse(Javascript, []byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tree.Query("(nonexistent_node) @x"); err == nil {
		t.Fatal("bad node kind accepted")
	}
	q, err := NewQuery(Javascript, "(identifier) @id")
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Matches(tree)) != 1 {
		t.Fatal("query found nothing")
	}
	q.Close()
	q.Close()
	if q.Matches(tree) != nil {
		t.Fatal("closed query still runs")
	}
	tree.Close()
	tree.Close()
}

func TestScriptSpans(t *testing.T) {
	html := []byte(`<html><head><SCRIPT defer src="/x.js"></script>
<script type="text/template"><b></script>
<script>var a = "</scr" + "ipt>";</script>
<script type='application/json' data-x="a>b">{"a":1}</script>
<SCRIPT type="module">
import x from "y";
</SCRIPT>
<script>unterminated`)
	spans := ScriptSpans(html)
	var bodies []string
	for _, s := range spans {
		bodies = append(bodies, string(html[s.Start:s.End]))
	}
	want := []string{`var a = "</scr" + "ipt>";`, "\nimport x from \"y\";\n", "unterminated"}
	if !reflect.DeepEqual(bodies, want) {
		t.Fatalf("bodies = %q", bodies)
	}
	for _, s := range spans {
		if s.Start > s.End || s.End > len(html) {
			t.Fatalf("bad span %#v", s)
		}
	}
	if got := ScriptSpans([]byte("<p>no scripts</p><scripty>not a script</scripty>")); got != nil {
		t.Fatalf("spans = %#v", got)
	}
	if got := ScriptSpans(nil); got != nil {
		t.Fatalf("spans = %#v", got)
	}
}
