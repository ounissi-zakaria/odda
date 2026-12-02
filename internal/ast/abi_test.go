package ast

import (
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func TestGrammarABICompatibility(t *testing.T) {
	l, err := language(Javascript)
	if err != nil {
		t.Fatal(err)
	}
	abi := l.AbiVersion()
	t.Logf("tree-sitter core LANGUAGE_VERSION=%d (min compatible %d); tree-sitter-javascript ABI=%d", sitter.LANGUAGE_VERSION, sitter.MIN_COMPATIBLE_LANGUAGE_VERSION, abi)
	if abi < sitter.MIN_COMPATIBLE_LANGUAGE_VERSION || abi > sitter.LANGUAGE_VERSION {
		t.Fatalf("grammar ABI %d outside core range [%d, %d]", abi, sitter.MIN_COMPATIBLE_LANGUAGE_VERSION, sitter.LANGUAGE_VERSION)
	}
	tree, err := Parse(Javascript, []byte(`const a = "/x.js"; fetch(a);`))
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if tree.HasError() {
		t.Fatal("clean sample parsed with errors")
	}
	matches, err := tree.Query("(call_expression function: (identifier) @fn) @call")
	if err != nil || len(matches) != 1 || matches[0].Captures[0].Text != "fetch(a)" {
		t.Fatalf("matches = %v err = %v", matches, err)
	}
}
