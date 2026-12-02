package browser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const cappedTree = `- main [ref=e2]:
  - heading "Docs" [level=1] [ref=e3]
  - navigation [ref=e4]:
    - link "Home" [ref=e5] [cursor=pointer]:
      - /url: "#"
    - link "About" [ref=e6] [cursor=pointer]:
      - /url: "#"
  - generic [ref=e7]:
    - heading "Topics" [level=2] [ref=e8]
    - list [ref=e9]`

const fullTree = `- main [ref=e2]:
  - heading "Docs" [level=1] [ref=e3]
  - navigation [ref=e4]:
    - link "Home" [ref=e5] [cursor=pointer]:
      - /url: "#"
    - link "About" [ref=e6] [cursor=pointer]:
      - /url: "#"
  - generic [ref=e7]:
    - heading "Topics" [level=2] [ref=e8]
    - list [ref=e9]:
      - listitem [ref=e10]:
        - button "Alpha" [ref=e11]
      - listitem [ref=e12]:
        - button "Beta" [ref=e13]`

func TestSplitlines(t *testing.T) {
	cases := map[string][]string{
		"":                       {},
		"\n":                     {""},
		"a\n":                    {"a"},
		"a\nb":                   {"a", "b"},
		"a\r\nb\rc\nd\n\n":       {"a", "b", "c", "d", ""},
		"a\vb\fc\x1cd":           {"a", "b", "c", "d"},
		"a\u0085b\u2028c\u2029d": {"a", "b", "c", "d"},
		"ünï\nx":                 {"ünï", "x"},
	}
	for in, want := range cases {
		if got := splitlines(in); len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Errorf("splitlines(%q) = %q, want %q", in, got, want)
		}
	}
}

// See ADR-0025.
func TestMaxContentDepthIgnoresPropLines(t *testing.T) {
	if got := MaxContentDepth(splitlines(cappedTree)); got != 2 {
		t.Fatalf("capped depth = %d", got)
	}
	if got := MaxContentDepth(splitlines(fullTree)); got != 4 {
		t.Fatalf("full depth = %d", got)
	}
	if got := MaxContentDepth(splitlines("- main [ref=e2]:\n  - /url: #")); got != 0 {
		t.Fatalf("prop-only depth = %d", got)
	}
}

// See ADR-0025.
func TestCappedTreeGetsBoundaryTagAndNote(t *testing.T) {
	out := AnnotateCappedSnapshot(cappedTree, fullTree, 2)
	lines := splitlines(out)
	if len(lines) != len(splitlines(cappedTree))+2 {
		t.Fatalf("line count = %d:\n%s", len(lines), out)
	}
	want := splitlines(cappedTree)
	want[len(want)-1] = strings.Replace(want[len(want)-1], "- list [ref=e9]", "- list [ref=e9] [deeper=2]", 1)
	if !reflect.DeepEqual(lines[:len(lines)-2], want) {
		t.Fatalf("tagged tree = %q", lines[:len(lines)-2])
	}
	if lines[len(lines)-2] != "" {
		t.Fatal("expected a blank line before the note")
	}
	note := "[snapshot capped at depth 2 — tree is 4 levels deep, 4 lines hidden; raise depth to see everything, or page_find to search without the full tree]"
	if lines[len(lines)-1] != note {
		t.Fatalf("note = %q", lines[len(lines)-1])
	}
}

// See ADR-0025.
func TestBoundaryWithPropsKeepsColon(t *testing.T) {
	capped := "- main [ref=e2]:\n  - link \"Docs\" [ref=e5] [cursor=pointer]:\n    - /url: \"/docs\""
	full := "- main [ref=e2]:\n  - link \"Docs\" [ref=e5] [cursor=pointer]\n    - /url: \"/docs\"\n    - text: \"Docs\"\n    - text: \" updated\""
	out := AnnotateCappedSnapshot(capped, full, 1)
	if !strings.Contains(out, `  - link "Docs" [ref=e5] [cursor=pointer] [deeper=1]:`) {
		t.Fatalf("tag = %q", out)
	}
	if !regexp.MustCompile(`tree is 2 levels deep, 2 lines hidden`).MatchString(out) {
		t.Fatalf("note = %q", out)
	}
}

// See ADR-0025.
func TestFalseAlarmAllLeavesStaysClean(t *testing.T) {
	if got := AnnotateCappedSnapshot(cappedTree, cappedTree, 2); got != cappedTree {
		t.Fatalf("expected the capped tree untouched, got %q", got)
	}
}

// See ADR-0025.
func TestDriftDegradesToSilence(t *testing.T) {
	drifted := strings.Replace(fullTree, "- list [ref=e9]:", "- list [ref=e99]:", 1)
	if got := AnnotateCappedSnapshot(cappedTree, drifted, 2); got != cappedTree {
		t.Fatalf("expected the capped tree untouched, got %q", got)
	}
}

// See ADR-0025.
func TestBoxTagsAlignAcrossRenders(t *testing.T) {
	var boxed []string
	for _, l := range splitlines(cappedTree) {
		if l != "" {
			l += " [box=8,21,1264,18]"
		}
		boxed = append(boxed, l)
	}
	out := AnnotateCappedSnapshot(strings.Join(boxed, "\n"), fullTree, 2)
	if !regexp.MustCompile(`- list \[ref=e9\] \[box=[^\]]*\] \[deeper=2\]`).MatchString(out) {
		t.Fatalf("tag = %q", out)
	}
	if !strings.Contains(out, "[snapshot capped at depth 2 —") {
		t.Fatalf("note missing: %q", out)
	}
}

// See ADR-0026.
func TestRenderSnapshotDiff(t *testing.T) {
	oldText := `- main [ref=e2]:
  - heading "Diff target" [level=1] [ref=e3]
  - list [ref=e4]:
    - listitem [ref=e5]:
      - text: alpha item
    - listitem [ref=e6]:
      - text: beta item
  - button "Add item" [ref=e7]`
	newText := `- main [ref=e2]:
  - heading "Renamed heading" [level=1] [ref=e3]
  - list [ref=e4]:
    - listitem [ref=e6]:
      - text: beta item
    - listitem [ref=e9]:
      - text: gamma item
      - button "gamma action" [ref=e10]
  - button "Add item" [ref=e7]`
	diff := renderSnapshotDiff(oldText, newText)
	want := `[1] main [ref=e2]
-  - heading "Diff target" [level=1] [ref=e3]
+  - heading "Renamed heading" [level=1] [ref=e3]
[2] main [ref=e2] > list [ref=e4] > listitem [ref=e6]
-      - text: alpha item
+      - text: beta item
[3] main [ref=e2] > list [ref=e4] > listitem [ref=e9]
-      - text: beta item
+      - text: gamma item
+      - button "gamma action" [ref=e10]`
	if diff != want {
		t.Fatalf("diff =\n%s\nwant\n%s", diff, want)
	}
	if got := renderSnapshotDiff(oldText, oldText); got != "" {
		t.Fatalf("identical trees must diff to nothing, got %q", got)
	}
	boxed := regexp.MustCompile(` \[box=[^\]]*\]`).ReplaceAllString(oldText, " [box=1,2,3,4]")
	if got := renderSnapshotDiff(oldText, boxed); got != "" {
		t.Fatalf("box churn must not read as change, got %q", got)
	}
	refChurn := strings.Replace(oldText, "[ref=e5]", "[ref=e555]", 1)
	if got := renderSnapshotDiff(oldText, refChurn); got != "" {
		t.Fatalf("ref churn must not read as change, got %q", got)
	}
	annotated := strings.Replace(oldText, "- list [ref=e4]:", "- list [ref=e4] [deeper=2]:", 1) + "\n\n[snapshot capped at depth 2 — tree is 4 levels deep, 4 lines hidden; raise depth to see everything, or page_find to search without the full tree]"
	if got := renderSnapshotDiff(oldText, annotated); got != "" {
		t.Fatalf("annotation churn must not read as change, got %q", got)
	}
	deleted := strings.Replace(oldText, "    - listitem [ref=e6]:\n      - text: beta item\n", "", 1)
	if got := renderSnapshotDiff(oldText, deleted); got != "[1] main [ref=e2] > list [ref=e4]\n-    - listitem [ref=e6]:\n-      - text: beta item" {
		t.Fatalf("pure deletion = %q", got)
	}
}

// See ADR-0026.
func TestRenderFind(t *testing.T) {
	text := `- page:
  - main:
    - heading "Signup form" [ref=e1]
    - textbox "Email address" [ref=e2]
    - textbox "Email confirmation" [ref=e3]
    - paragraph: Filler paragraph one
    - paragraph: Filler paragraph two
    - paragraph: Filler paragraph three
    - paragraph: Filler paragraph four
    - link "Pricing overview" [ref=e4]
  - contentinfo:
    - link "Download report" [ref=e5]`
	found := renderFind(text, regexp.MustCompile(`[Ee]mail`))
	blocks := strings.Split(found, "\n\n")
	if len(blocks) != 1 {
		t.Fatalf("adjacent matches must coalesce: %q", found)
	}
	if !strings.HasPrefix(found, "[1] page > main\n") || !strings.Contains(found, "Email address") || !strings.Contains(found, "Email confirmation") {
		t.Fatalf("find = %q", found)
	}
	if strings.Contains(found, "Pricing overview") {
		t.Fatalf("context must stay at %d lines: %q", findContextLines, found)
	}
	two := renderFind(text, regexp.MustCompile(`(Signup form|Download report)`))
	blocks = strings.Split(two, "\n\n")
	if len(blocks) != 2 || !strings.HasPrefix(blocks[0], "[1] page > main\n") || !strings.HasPrefix(blocks[1], "[2] page > contentinfo\n") {
		t.Fatalf("two windows expected: %q", two)
	}
	if got := renderFind(text, regexp.MustCompile(`nope`)); got != "No matches for /nope/ in snapshot" {
		t.Fatalf("no-match message = %q", got)
	}
	if got := renderFind(text, regexp.MustCompile(`(?i)EMAIL`)); !strings.Contains(got, "Email address") {
		t.Fatalf("case-insensitive find = %q", got)
	}
}

func TestSequenceMatcherParityWithPythondifflib(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	python := filepath.Join(root, ".venv", "bin", "python")
	if _, err := os.Stat(python); err != nil {
		t.Skip("python venv not available")
	}
	rng := rand.New(rand.NewPCG(7, 7))
	var cases [][2][]string
	pairs := [][2]string{{cappedTree, fullTree}, {fullTree, cappedTree}}
	for range 12 {
		a := make([]string, rng.IntN(40))
		for i := range a {
			a[i] = fmt.Sprintf("k%d", rng.IntN(6))
		}
		b := make([]string, rng.IntN(40))
		for i := range b {
			b[i] = fmt.Sprintf("k%d", rng.IntN(6))
		}
		pairs = append(pairs, [2]string{strings.Join(a, "\n"), strings.Join(b, "\n")})
	}
	for _, p := range pairs {
		a, _ := diffableLines(p[0])
		b, _ := diffableLines(p[1])
		cases = append(cases, [2][]string{a, b})
	}
	input, _ := json.Marshal(cases)
	script := `
import difflib, json, sys
cases = json.loads(sys.stdin.read())
out = []
for a, b in cases:
    sm = difflib.SequenceMatcher(a=a, b=b, autojunk=False)
    out.append([list(op) for op in sm.get_opcodes()])
print(json.dumps(out))
`
	cmd := exec.Command(python, "-c", script)
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("python: %v", err)
	}
	var want [][][5]any
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		ops := newSequenceMatcher(c[0], c[1]).opcodes()
		if len(ops) != len(want[i]) {
			t.Fatalf("case %d: %d opcodes, python %d", i, len(ops), len(want[i]))
		}
		for j, op := range ops {
			w := want[i][j]
			if op.tag != w[0] || float64(op.i1) != w[1] || float64(op.i2) != w[2] || float64(op.j1) != w[3] || float64(op.j2) != w[4] {
				t.Fatalf("case %d opcode %d = %+v, python %v", i, j, op, w)
			}
		}
	}
}

// See ADR-0028, ADR-0029.
func TestDrawAnnotations(t *testing.T) {
	target := filepath.Join(t.TempDir(), "nested", "shot.jpeg")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	snapshot := "- button \"Go\" [ref=e3] [box=100,80,120,40]\n- input \"Query\" [ref=f1e4] [box=300,200,200,32]\n- link \"No box\" [ref=e5]\n- img \"Tiny\" [ref=e6] [box=0,0,0,5]"
	legend, err := drawAnnotations(blankPNG(640, 480), snapshot, 1, target)
	if err != nil {
		t.Fatal(err)
	}
	if legend != "n,ref,x,y,w,h\n1,e3,100,80,120,40\n2,f1e4,300,200,200,32" {
		t.Fatalf("legend = %q", legend)
	}
	img := decodeJPEG(t, target)
	if img.Bounds() != image.Rect(0, 0, 640, 480) {
		t.Fatalf("bounds = %v", img.Bounds())
	}
	for _, pt := range [][2]int{{100, 80}, {219, 119}, {300, 200}, {499, 231}} {
		if !magentaish(img.At(pt[0], pt[1]).RGBA()) {
			t.Errorf("box stroke missing at %v", pt)
		}
	}
	if magentaish(img.At(150, 100).RGBA()) {
		t.Error("box interior must stay untouched")
	}
	chip := false
	for x := 100; x < 112; x++ {
		for y := 80; y < 92; y++ {
			if magentaish(img.At(x, y).RGBA()) {
				chip = true
			}
		}
	}
	if !chip {
		t.Error("marker chip missing near (100, 80)")
	}
	white := false
	for x := 95; x < 118; x++ {
		for y := 50; y < 78; y++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r > 60000 && g > 60000 && b > 60000 {
				white = true
			}
		}
	}
	if !white {
		t.Error("chip outline (white) missing")
	}

	empty, err := drawAnnotations(blankPNG(10, 10), "- text: nothing here", 1, filepath.Join(t.TempDir(), "x.jpeg"))
	if err != nil || empty != "" {
		t.Fatalf("zero-ref annotate must yield no legend: %q %v", empty, err)
	}
	clipped, err := drawAnnotations(blankPNG(50, 50), "- button \"Go\" [ref=e1] [box=-30,-20,200,100]", 1, filepath.Join(t.TempDir(), "y.jpeg"))
	if err != nil || clipped != "n,ref,x,y,w,h\n1,e1,-30,-20,200,100" {
		t.Fatalf("legend keeps viewport boxes: %q %v", clipped, err)
	}
}

func decodeJPEG(t *testing.T, path string) image.Image {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func magentaish(r, g, b, _ uint32) bool {
	return r > 200<<8 && b > 200<<8 && g < 120<<8
}

func TestPNGToRGBAKeepsOpaquePixels(t *testing.T) {
	var buf bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			c := color.NRGBA{10, 20, 30, 255}
			if x >= 16 {
				c = color.NRGBA{200, 0, 200, 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "plain.jpeg")
	if legend, err := drawAnnotations(buf.Bytes(), "- text: none", 1, target); err != nil || legend != "" {
		t.Fatalf("plain redraw: %q %v", legend, err)
	}
	out := decodeJPEG(t, target)
	r, g, b, _ := out.At(24, 16).RGBA()
	if r < 170<<8 || b < 170<<8 || g > 40<<8 {
		t.Fatalf("pixel drifted: %d %d %d", r>>8, g>>8, b>>8)
	}
}
