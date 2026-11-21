// See GLOSSARY.md.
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
	progressFile   = "progress.json"
)

var valueFiles = []string{linksFile, wordsFile, candidatesFile, secretsFile}

type Store struct {
	dir  string
	seen map[string]map[string]bool
}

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

func (s *Store) Dir() string { return s.dir }

func (s *Store) AppendLink(value, host, flowID string) error {
	return s.appendValue(linksFile, value, host, flowID)
}

func (s *Store) AppendWord(value, host, flowID string) error {
	return s.appendValue(wordsFile, value, host, flowID)
}

func (s *Store) AppendCandidate(value, host, flowID string) error {
	return s.appendValue(candidatesFile, value, host, flowID)
}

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

func (s *Store) AppendRun(manifest any) error {
	return s.appendJSONL(runsFile, manifest)
}

func (s *Store) WriteProgress(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, progressFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, progressFile))
}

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
