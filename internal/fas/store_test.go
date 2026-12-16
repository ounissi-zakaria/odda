package fas

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

func newTestStore(t *testing.T) *store {
	t.Helper()
	s, err := newStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return s
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range splitLines(data) {
		if len(line) > 0 {
			out = append(out, string(line))
		}
	}
	return out
}

func splitLines(data []byte) [][]byte {
	var out [][]byte
	start := 0
	for i, b := range data {
		if b == '\n' {
			out = append(out, data[start:i])
			start = i + 1
		}
	}
	return append(out, data[start:])
}

func TestStoreAppendLinkWritesOneLine(t *testing.T) {
	s := newTestStore(t)
	if err := s.appendLink("https://x.example.com/a", "example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(s.dir, "links.jsonl"))
	if len(lines) != 1 {
		t.Fatalf("want 1 line, got %d", len(lines))
	}
	if lines[0] != `{"value": "https://x.example.com/a", "host": "example.com", "first_seen_flow": "00001"}` {
		t.Fatalf("line = %q", lines[0])
	}
}

func TestStoreSameValueIsNotReAppended(t *testing.T) {
	s := newTestStore(t)
	if err := s.appendLink("https://x.example.com/a", "example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	if err := s.appendLink("https://x.example.com/a", "example.com", "00002"); err != nil {
		t.Fatal(err)
	}
	if got := len(readLines(t, filepath.Join(s.dir, "links.jsonl"))); got != 1 {
		t.Fatalf("re-append wrote a second line; lines = %d", got)
	}
}

func TestStoreReloadDoesNotReAppend(t *testing.T) {
	dir := t.TempDir()
	s1, err := newStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.appendCandidate(key{name: "pageSize", flag: "1"}, "example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	s1.close()
	s2, err := newStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.close()
	if err := s2.appendCandidate(key{name: "pageSize", flag: "0"}, "example.com", "00009"); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(dir, "candidates.jsonl"))
	if len(lines) != 1 || lines[0] != `{"value": "pageSize", "host": "example.com", "first_seen_flow": "00001", "flag": "1"}` {
		t.Fatalf("reload re-appended; lines = %q", lines)
	}
	snap := s2.snapshot("example.com")
	if !reflect.DeepEqual(snap.cands, []string{"pageSize"}) || snap.flags["pageSize"] != "1" {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestStoreSameValueDifferentHostIsSeparateLine(t *testing.T) {
	s := newTestStore(t)
	if err := s.appendCandidate(key{name: "pageSize"}, "a.example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	if err := s.appendCandidate(key{name: "pageSize"}, "b.example.com", "00002"); err != nil {
		t.Fatal(err)
	}
	if got := len(readLines(t, filepath.Join(s.dir, "candidates.jsonl"))); got != 2 {
		t.Fatalf("value+host should be distinct records; lines = %d", got)
	}
}

func TestStoreCandidateFlagKeepsFirstObservedValue(t *testing.T) {
	s := newTestStore(t)
	if err := s.appendCandidate(key{name: "debug", flag: "true"}, "example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	if err := s.appendCandidate(key{name: "debug", flag: "false"}, "example.com", "00002"); err != nil {
		t.Fatal(err)
	}
	if err := s.appendCandidate(key{name: "plain"}, "example.com", "00003"); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(s.dir, "candidates.jsonl"))
	want := []string{
		`{"value": "debug", "host": "example.com", "first_seen_flow": "00001", "flag": "true"}`,
		`{"value": "plain", "host": "example.com", "first_seen_flow": "00003"}`,
	}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("lines = %q", lines)
	}
	snap := s.snapshot("example.com")
	if !reflect.DeepEqual(snap.cands, []string{"debug", "plain"}) || snap.flags["debug"] != "true" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if _, ok := snap.flags["plain"]; ok {
		t.Fatalf("plain key must not carry a flag: %+v", snap.flags)
	}
}

func TestStoreBadLineFailsToLoad(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "words.jsonl"), []byte("{\"value\": \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := newStore(dir); err == nil {
		t.Fatal("expected error for malformed words.jsonl")
	}
}

func TestStoreCreatesDirLazily(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fas")
	s, err := newStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("New must not create the fas dir: %v", err)
	}
	if err := s.appendWord("x", "h", "00001"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "words.jsonl")); err != nil {
		t.Fatal(err)
	}
}

func TestStoreAppendRunWritesVerbatimJSON(t *testing.T) {
	s := newTestStore(t)
	if err := s.appendRun(pyjson.Obj{{Key: "run_id", Value: "r1"}, {Key: "flow_id", Value: "00001"}, {Key: "requests_sent", Value: 3}, {Key: "notes", Value: nil}, {Key: "discovered", Value: []any{}}}); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(s.dir, "runs.jsonl"))
	if len(lines) != 1 {
		t.Fatalf("want 1 line, got %d", len(lines))
	}
	if lines[0] != `{"run_id": "r1", "flow_id": "00001", "requests_sent": 3, "notes": null, "discovered": []}` {
		t.Fatalf("run line = %q", lines[0])
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got["run_id"] != "r1" || got["requests_sent"] != float64(3) {
		t.Fatalf("run line = %q", lines[0])
	}
}

func TestStoreWriteProgressRewritesInPlace(t *testing.T) {
	s := newTestStore(t)
	for _, sent := range []int{1, 25, 50} {
		if err := s.writeProgress(pyjson.Obj{{Key: "run_id", Value: "r1"}, {Key: "sent", Value: sent}}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(s.dir, "progress.json"))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got["run_id"] != "r1" || got["sent"] != float64(sent) {
			t.Fatalf("progress = %q", data)
		}
	}
	if _, err := os.Stat(filepath.Join(s.dir, "progress.json.tmp")); !os.IsNotExist(err) {
		t.Fatalf("temp progress file left behind: %v", err)
	}
}

func TestStoreSnapshotReturnsOnlyThatHost(t *testing.T) {
	s := newTestStore(t)
	for _, c := range []struct {
		k    key
		host string
	}{
		{key{name: "pageSize"}, "a.example.com"},
		{key{name: "debug", flag: "false"}, "a.example.com"},
		{key{name: "token"}, "b.example.com"},
	} {
		if err := s.appendCandidate(c.k, c.host, "00001"); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.appendWord("w", "b.example.com", "00001")
	s.addJSONKeys("a.example.com\x00sha1", []key{{name: "limit"}, {name: "page", flag: "1"}})
	s.addJSONKeys("b.example.com\x00sha1", []key{{name: "other"}})
	s.addJSONKeys("a.example.com\x00sha1", []key{{name: "dup"}})
	s.addJSONKeys("a.example.com\x00sha2", nil)

	snap := s.snapshot("a.example.com")
	if !reflect.DeepEqual(snap.cands, []string{"pageSize", "debug"}) || snap.words != nil {
		t.Fatalf("snapshot cands/words = %v / %v", snap.cands, snap.words)
	}
	if !reflect.DeepEqual(snap.flags, map[string]string{"debug": "false"}) {
		t.Fatalf("flags = %v", snap.flags)
	}
	if len(snap.json) != 1 || !reflect.DeepEqual(snap.json[0], []key{{name: "limit"}, {name: "page", flag: "1"}}) {
		t.Fatalf("json groups = %+v", snap.json)
	}
	other := s.snapshot("b.example.com")
	if !reflect.DeepEqual(other.cands, []string{"token"}) || !reflect.DeepEqual(other.words, []string{"w"}) || len(other.json) != 1 {
		t.Fatalf("other host snapshot = %+v", other)
	}
}

func TestStoreLoadsWordsJITFromDisk(t *testing.T) {
	s := newTestStore(t)
	if err := s.appendWord("alpha", "a.example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	if err := s.appendWord("beta", "b.example.com", "00002"); err != nil {
		t.Fatal(err)
	}
	if err := s.appendWord("gamma", "a.example.com", "00003"); err != nil {
		t.Fatal(err)
	}
	if err := s.appendWord("alpha", "a.example.com", "00004"); err != nil {
		t.Fatal(err)
	}
	if got := s.snapshot("a.example.com").words; !reflect.DeepEqual(got, []string{"alpha", "gamma"}) {
		t.Fatalf("a words = %v", got)
	}
	if got := s.snapshot("b.example.com").words; !reflect.DeepEqual(got, []string{"beta"}) {
		t.Fatalf("b words = %v", got)
	}
	if got := s.snapshot("missing.example.com").words; got != nil {
		t.Fatalf("missing host words = %v, want nil", got)
	}
	if err := os.Remove(filepath.Join(s.dir, wordsFile)); err != nil {
		t.Fatal(err)
	}
	if got := s.snapshot("a.example.com").words; got != nil {
		t.Fatalf("words should be read JIT from disk, got %v after removal", got)
	}
}
