package scanner

import (
	"testing"

	"github.com/ounissi-zakaria/odda/internal/ast"
)

func TestStructuralParseIsServedToLaterConsumers(t *testing.T) {
	script := `const inline = {version: "1.2.3"};`
	for _, tc := range []struct{ mode, text, script string }{
		{modeJS, script, script},
		{modeHTML, "<p>readme</p><script>" + script + "</script>", script},
	} {
		in, err := prepareStructural(tc.mode, tc.text)
		if err != nil {
			t.Fatal(err)
		}
		if len(in.scripts) != 1 {
			t.Fatalf("%s: scripts = %d, want 1", tc.mode, len(in.scripts))
		}
		in.close()
		before := ast.ParseCacheStats()
		tree, err := ast.Parse(ast.Javascript, []byte(tc.script))
		if err != nil {
			t.Fatal(err)
		}
		tree.Close()
		after := ast.ParseCacheStats()
		if after.Parses != before.Parses || after.Hits != before.Hits+1 {
			t.Fatalf("%s: a later consumer of the same script parsed again: %+v -> %+v", tc.mode, before, after)
		}
	}
}
