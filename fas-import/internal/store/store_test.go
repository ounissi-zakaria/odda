package store_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"odda-fas/internal/store"
)

func TestAppendLinkWritesOneLine(t *testing.T) {
	s := newTestStore(t)
	if err := s.AppendLink("https://x.example.com/a", "example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(s.Dir(), "links.jsonl"))
	if len(lines) != 1 {
		t.Fatalf("want 1 line, got %d", len(lines))
	}
	var got map[string]any
	if err := json.Unmarshal(lines[0], &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"value":           "https://x.example.com/a",
		"host":            "example.com",
		"first_seen_flow": "00001",
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("line %q field %q = %v, want %v", lines[0], k, got[k], v)
		}
	}
}

func TestSameValueIsNotReAppended(t *testing.T) {
	s := newTestStore(t)
	if err := s.AppendLink("https://x.example.com/a", "example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLink("https://x.example.com/a", "example.com", "00002"); err != nil {
		t.Fatal(err)
	}
	if got := len(readLines(t, filepath.Join(s.Dir(), "links.jsonl"))); got != 1 {
		t.Fatalf("re-append wrote a second line; lines = %d", got)
	}
}

func TestReloadDoesNotReAppend(t *testing.T) {
	dir := t.TempDir()
	s1, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.AppendCandidate("pageSize", "example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	s2, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.AppendCandidate("pageSize", "example.com", "00009"); err != nil {
		t.Fatal(err)
	}
	if got := len(readLines(t, filepath.Join(dir, "candidates.jsonl"))); got != 1 {
		t.Fatalf("reload re-appended; lines = %d", got)
	}
}

func TestSameValueDifferentHostIsSeparateLine(t *testing.T) {
	s := newTestStore(t)
	if err := s.AppendCandidate("pageSize", "a.example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendCandidate("pageSize", "b.example.com", "00002"); err != nil {
		t.Fatal(err)
	}
	if got := len(readLines(t, filepath.Join(s.Dir(), "candidates.jsonl"))); got != 2 {
		t.Fatalf("value+host should be distinct records; lines = %d", got)
	}
}

func TestAppendSecretLineShape(t *testing.T) {
	s := newTestStore(t)
	if err := s.AppendSecret("aws-key", "AKIAIOSFODNN7EXAMPLE", "high", "example.com", "00001"); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(s.Dir(), "secrets.jsonl"))
	if len(lines) != 1 {
		t.Fatalf("want 1 line, got %d", len(lines))
	}
	var got map[string]any
	if err := json.Unmarshal(lines[0], &got); err != nil {
		t.Fatal(err)
	}
	if got["kind"] != "aws-key" || got["value"] != "AKIAIOSFODNN7EXAMPLE" ||
		got["severity"] != "high" || got["host"] != "example.com" || got["first_seen_flow"] != "00001" {
		t.Fatalf("secret line = %q", lines[0])
	}
}

func TestAppendRunWritesVerbatimJSON(t *testing.T) {
	s := newTestStore(t)
	manifest := map[string]any{"run_id": "r1", "flow_id": "00001", "requests_sent": 3}
	if err := s.AppendRun(manifest); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(s.Dir(), "runs.jsonl"))
	if len(lines) != 1 {
		t.Fatalf("want 1 line, got %d", len(lines))
	}
	var got map[string]any
	if err := json.Unmarshal(lines[0], &got); err != nil {
		t.Fatal(err)
	}
	if got["run_id"] != "r1" || got["requests_sent"] != float64(3) {
		t.Fatalf("run line = %q", lines[0])
	}
}

func TestWriteProgressRewritesInPlace(t *testing.T) {
	s := newTestStore(t)
	for _, sent := range []int{1, 25, 50} {
		if err := s.WriteProgress(map[string]any{"run_id": "r1", "sent": sent}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(s.Dir(), "progress.json"))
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
}

func TestCandidatesForHostReturnsOnlyThatHost(t *testing.T) {
	s := newTestStore(t)
	for _, c := range []struct{ name, host string }{
		{"pageSize", "a.example.com"},
		{"debug", "a.example.com"},
		{"token", "b.example.com"},
	} {
		if err := s.AppendCandidate(c.name, c.host, "00001"); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.CandidatesForHost("a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "debug" || got[1] != "pageSize" {
		t.Fatalf("CandidatesForHost = %v", got)
	}
}

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readLines(t *testing.T, path string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, line := range splitLines(data) {
		if len(line) > 0 {
			out = append(out, line)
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
	out = append(out, data[start:])
	return out
}
