// Package store appends fas's own findings under .odda/fas/: greppable
// JSONL files, one line per value. fas never writes odda's files.
package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	linksFile      = "links.jsonl"
	wordsFile      = "words.jsonl"
	candidatesFile = "candidates.jsonl"
	secretsFile    = "secrets.jsonl"
	runsFile       = "runs.jsonl"
)

var valueFiles = []string{linksFile, wordsFile, candidatesFile, secretsFile}

// Store appends to one fas store dir and remembers what is already on
// disk so a value is written once per host.
type Store struct {
	dir  string
	seen map[string]map[string]bool
}

// New opens (creating if needed) the store dir and loads existing
// (value, host) keys so this session never re-appends them.
func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, seen: map[string]map[string]bool{}}
	for _, f := range valueFiles {
		s.seen[f] = map[string]bool{}
		if err := s.loadSeen(f); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Dir is the store's on-disk location.
func (s *Store) Dir() string { return s.dir }

// AppendLink records a Link first seen in a Flow.
func (s *Store) AppendLink(value, host, flowID string) error {
	return s.appendValue(linksFile, value, host, flowID)
}

// AppendWord records a harvested Word.
func (s *Store) AppendWord(value, host, flowID string) error {
	return s.appendValue(wordsFile, value, host, flowID)
}

// AppendCandidate records a Candidate parameter name.
func (s *Store) AppendCandidate(value, host, flowID string) error {
	return s.appendValue(candidatesFile, value, host, flowID)
}

// AppendSecret records a Secret with kind and severity.
func (s *Store) AppendSecret(kind, value, severity, host, flowID string) error {
	line := map[string]string{
		"kind":            kind,
		"value":           value,
		"severity":        severity,
		"host":            host,
		"first_seen_flow": flowID,
	}
	if s.seen[secretsFile][dedupeKey(value, host)] {
		return nil
	}
	if err := s.appendJSONL(secretsFile, line); err != nil {
		return err
	}
	s.seen[secretsFile][dedupeKey(value, host)] = true
	return nil
}

// AppendRun appends a guess-run manifest verbatim; runs are never deduped.
func (s *Store) AppendRun(manifest any) error {
	return s.appendJSONL(runsFile, manifest)
}

// CandidatesForHost lists this host's harvested Candidate names, sorted.
func (s *Store) CandidatesForHost(host string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, candidatesFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec struct {
			Value string `json:"value"`
			Host  string `json:"host"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("candidates.jsonl: bad line: %w", err)
		}
		if rec.Host == host {
			names = append(names, rec.Value)
		}
	}
	sort.Strings(names)
	return names, nil
}

func (s *Store) appendValue(file, value, host, flowID string) error {
	key := dedupeKey(value, host)
	if s.seen[file][key] {
		return nil
	}
	line := map[string]string{
		"value":           value,
		"host":            host,
		"first_seen_flow": flowID,
	}
	if err := s.appendJSONL(file, line); err != nil {
		return err
	}
	s.seen[file][key] = true
	return nil
}

func (s *Store) appendJSONL(file string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

func (s *Store) loadSeen(file string) error {
	data, err := os.ReadFile(filepath.Join(s.dir, file))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec struct {
			Value string `json:"value"`
			Host  string `json:"host"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return fmt.Errorf("%s: bad line: %w", file, err)
		}
		s.seen[file][dedupeKey(rec.Value, rec.Host)] = true
	}
	return nil
}

func dedupeKey(value, host string) string {
	return strings.Join([]string{value, host}, "\x00")
}
