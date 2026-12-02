package ast

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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

func TestJSLinksCorpusParity(t *testing.T) {
	snapshot, root := os.Getenv("ODDA_JSLUICE_SNAPSHOT"), os.Getenv("ODDA_JSLUICE_ROOT")
	if snapshot == "" || root == "" {
		t.Skip("set ODDA_JSLUICE_SNAPSHOT and ODDA_JSLUICE_ROOT to run the corpus parity check")
	}
	runParity(t, root, loadSnapshot(t, snapshot))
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
