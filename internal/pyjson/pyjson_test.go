package pyjson

import (
	"strings"
	"testing"
)

func TestMarshalMatchesPythonDumps(t *testing.T) {
	got, err := Marshal(Obj{
		{Key: "s", Value: "a<b>&\u2028☃ \"q\"\n"},
		{Key: "n", Value: nil},
		{Key: "f", Value: 1700000000.125},
		{Key: "big", Value: 1e16},
		{Key: "small", Value: 0.00001},
		{Key: "list", Value: []any{1, "x", true}},
		{Key: "ctrl", Value: "\x01"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(`{"s": "a<b>&@☃ \"q\"\n", "n": null, "f": 1700000000.125, "big": 1e+16, "small": 1e-05, "list": [1, "x", true], "ctrl": "\u0001"}`, "@", "\u2028")
	if string(got) != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	if FormatFloat(12.5) != "12.5" || FormatFloat(3) != "3" {
		t.Fatal("float formatting")
	}
}
