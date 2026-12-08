package ast

import "testing"

func TestValidateExpression(t *testing.T) {
	valid := []string{
		"greeting",
		"{ to: r, amt: o, sig: u }",
		"({ a: 1, b: [2, 3] })",
		"9007199254740993123n",
		"a?.b ?? c",
		"typeof u === 'string' && u.length > 0",
		"a + \"x\"",
	}
	for _, expr := range valid {
		if err := ValidateExpression(expr); err != nil {
			t.Errorf("ValidateExpression(%q) unexpected error: %v", expr, err)
		}
	}
	invalid := []string{
		"",
		"   ",
		"a +",
		"return x",
		"const x = 1",
		"1); alert(1); (2",
		"foo..bar",
	}
	for _, expr := range invalid {
		if err := ValidateExpression(expr); err == nil {
			t.Errorf("ValidateExpression(%q) expected error, got nil", expr)
		}
	}
}

func TestParseTargetExpression(t *testing.T) {
	cases := []struct {
		expr  string
		owner string
		prop  string
	}{
		{"atob", "", "atob"},
		{"window.fetch", "window", "fetch"},
		{"Element.prototype.innerHTML", "Element.prototype", "innerHTML"},
		{"window['VaultApp'].search", "window['VaultApp']", "search"},
		{"window['a.b']", "window", "a.b"},
		{`window["foo"]`, "window", "foo"},
	}
	for _, tc := range cases {
		got, err := ParseTargetExpression(tc.expr)
		if err != nil {
			t.Fatalf("ParseTargetExpression(%q) error: %v", tc.expr, err)
		}
		if got.Owner != tc.owner || got.Prop != tc.prop {
			t.Errorf("ParseTargetExpression(%q) = %+v, want owner=%q prop=%q", tc.expr, got, tc.owner, tc.prop)
		}
	}
	bad := []string{"", "   ", "1 + 2", "foo..bar", "foo()", "window[idx]", "a = b"}
	for _, expr := range bad {
		if got, err := ParseTargetExpression(expr); err == nil {
			t.Errorf("ParseTargetExpression(%q) = %+v, want error", expr, got)
		}
	}
}
