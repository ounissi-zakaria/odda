package ast

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

type parityCase struct {
	name string
	src  string
	want []string
}

func runParity(t *testing.T, root string, expected map[string][]string) {
	t.Helper()
	names := make([]string, 0, len(expected))
	for name := range expected {
		names = append(names, name)
	}
	sortStrings(names)
	mismatches := 0
	for _, name := range names {
		src, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		got := JSLinks(src)
		want := expected[name]
		if want == nil {
			want = []string{}
		}
		if got == nil {
			got = []string{}
		}
		if !reflect.DeepEqual(got, want) {
			mismatches++
			if mismatches <= 5 {
				t.Errorf("%s: got %d links, want %d\n  only got: %v\n  only want: %v", name, len(got), len(want), onlyIn(got, want), onlyIn(want, got))
			}
		}
	}
	if mismatches > 0 {
		t.Fatalf("%d/%d files differ", mismatches, len(names))
	}
}

func onlyIn(a, b []string) []string {
	other := make(map[string]bool, len(b))
	for _, s := range b {
		other[s] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range a {
		if !other[s] && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func loadSnapshot(t *testing.T, path string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string][]string
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	return expected
}

func TestJSLinksParity(t *testing.T) {
	dir := "testdata/jslinks"
	files, err := filepath.Glob(filepath.Join(dir, "*.js"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no parity inputs: %v", err)
	}
	runParity(t, dir, loadSnapshot(t, filepath.Join(dir, "jsluice.json")))
}

// See ADR-0053.
type jslinksAllowance struct {
	reason    string
	orderOnly bool
}

const jsluiceJSONP = ")]}' anti-hijack prefix followed by JSON: the 2023 grammar recovers without string nodes"

var jslinksSuperset = map[string]jslinksAllowance{
	"00312.js": {reason: "jsluice's 2023 grammar turns the top-level import{} bundle into one ERROR with template roles swapped; real strings become string_fragment"},
	"00960.js": {reason: "same bundle as 00312.js"},
	"01392.js": {reason: "same bundle as 00312.js"},
	"00545.js": {reason: "core 0.20.8 error recovery turns the first \"/search-ui/assets/\" into identifier soup inside an ERROR, so its first occurrence moves after .js/.css", orderOnly: true},
	"00583.js": {reason: "nested template literal: the 2023 grammar yields no string node for the inner poster=\"${c||...}\" URL"},
	"04908.js": {reason: jsluiceJSONP},
	"04912.js": {reason: jsluiceJSONP},
	"04913.js": {reason: jsluiceJSONP},
	"04914.js": {reason: jsluiceJSONP},
	"04916.js": {reason: jsluiceJSONP},
	"04918.js": {reason: jsluiceJSONP},
	"04919.js": {reason: jsluiceJSONP},
	"04920.js": {reason: jsluiceJSONP},
	"04921.js": {reason: jsluiceJSONP},
	"04922.js": {reason: jsluiceJSONP},
}

func TestJSLinksCorpusParity(t *testing.T) {
	snapshot, root := os.Getenv("ODDA_JSLUICE_SNAPSHOT"), os.Getenv("ODDA_JSLUICE_ROOT")
	if snapshot == "" || root == "" {
		t.Skip("set ODDA_JSLUICE_SNAPSHOT and ODDA_JSLUICE_ROOT to run the corpus parity check")
	}
	expected := loadSnapshot(t, snapshot)
	names := make([]string, 0, len(expected))
	for name := range expected {
		names = append(names, name)
	}
	sortStrings(names)
	for _, name := range names {
		src, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		checkCorpusLinks(t, name, src, JSLinks(src), expected[name])
	}
	for name := range jslinksSuperset {
		if _, ok := expected[name]; !ok {
			t.Errorf("allowlist entry %s is not in the corpus; drop it", name)
		}
	}
}

func checkCorpusLinks(t *testing.T, name string, src []byte, got, want []string) {
	t.Helper()
	if got == nil {
		got = []string{}
	}
	if want == nil {
		want = []string{}
	}
	missing, extra := onlyIn(want, got), onlyIn(got, want)
	if len(missing) > 0 {
		t.Errorf("%s: jsluice links missing from ours: %v\n  got:  %v\n  want: %v", name, missing, got, want)
		return
	}
	allowance, listed := jslinksSuperset[name]
	switch {
	case !listed:
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: differs from jsluice and is not on the allowlist\n  only got: %v\n  only want: %v", name, extra, missing)
		}
	case allowance.orderOnly:
		if len(extra) > 0 || !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: only the order may differ (%s)\n  only got: %v\n  only want: %v", name, allowance.reason, extra, missing)
		}
	default:
		for _, link := range extra {
			if !bytes.Contains(src, []byte(link)) {
				t.Errorf("%s: invented link %q (%s)", name, link, allowance.reason)
			}
		}
	}
}

func TestJSLinksRejectsGarbageAndHTML(t *testing.T) {
	if links := JSLinks([]byte("const x = 1; let y = {'a': /regex/};")); links != nil {
		t.Fatalf("plain code yielded links: %v", links)
	}
	html := []byte(`<html><body><script>fetch("/api/user?id=1");</script><script>var a = "https://example.test/x.js";</script></body></html>`)
	want := []string{"/api/user?id=1", "https://example.test/x.js"}
	if got := JSLinks(html); !reflect.DeepEqual(got, want) {
		t.Fatalf("html links = %v, want %v", got, want)
	}
}
