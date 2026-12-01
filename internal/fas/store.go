// See GLOSSARY.md, odda-fas ADR-0002.
package fas

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

const (
	linksFile      = "links.jsonl"
	wordsFile      = "words.jsonl"
	candidatesFile = "candidates.jsonl"
	runsFile       = "runs.jsonl"
	progressFile   = "progress.json"
)

var valueFiles = []string{linksFile, wordsFile, candidatesFile}

type store struct {
	dir       string
	mu        sync.Mutex
	files     map[string]*os.File
	seen      map[string]map[string]bool
	words     map[string][]string
	cands     map[string][]string
	flags     map[string]string
	jsonKeys  map[string][]key
	jsonOrder []string
}

func newStore(dir string) (*store, error) {
	s := &store{
		dir:      dir,
		files:    map[string]*os.File{},
		seen:     map[string]map[string]bool{},
		words:    map[string][]string{},
		cands:    map[string][]string{},
		flags:    map[string]string{},
		jsonKeys: map[string][]key{},
	}
	for _, f := range valueFiles {
		s.seen[f] = map[string]bool{}
		if err := s.load(f); err != nil {
			return nil, err
		}
	}
	return s, nil
}

type valueLine struct {
	Value         string `json:"value"`
	Host          string `json:"host"`
	FirstSeenFlow string `json:"first_seen_flow"`
	Flag          string `json:"flag"`
}

func (s *store) load(file string) error {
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
		var rec valueLine
		if err := json.Unmarshal(line, &rec); err != nil {
			return fmt.Errorf("%s: bad line: %w", file, err)
		}
		s.record(file, rec)
	}
	return nil
}

func dedupeKey(value, host string) string { return value + "\x00" + host }

func (s *store) record(file string, rec valueLine) {
	key := dedupeKey(rec.Value, rec.Host)
	s.seen[file][key] = true
	switch file {
	case wordsFile:
		s.words[rec.Host] = append(s.words[rec.Host], rec.Value)
	case candidatesFile:
		s.cands[rec.Host] = append(s.cands[rec.Host], rec.Value)
		if rec.Flag != "" {
			s.flags[key] = rec.Flag
		}
	}
}

func (s *store) appendLink(value, host, flowID string) error {
	return s.appendValue(linksFile, value, host, flowID, "")
}

func (s *store) appendWord(value, host, flowID string) error {
	return s.appendValue(wordsFile, value, host, flowID, "")
}

func (s *store) appendCandidate(k key, host, flowID string) error {
	return s.appendValue(candidatesFile, k.name, host, flowID, k.flag)
}

func (s *store) addJSONKeys(bodyKey string, keys []key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.jsonKeys[bodyKey]; ok || len(keys) == 0 {
		return
	}
	s.jsonKeys[bodyKey] = keys
	s.jsonOrder = append(s.jsonOrder, bodyKey)
}

func (s *store) appendValue(file, value, host, flowID, flag string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := dedupeKey(value, host)
	if s.seen[file][key] {
		return nil
	}
	obj := pyjson.Obj{{Key: "value", Value: value}, {Key: "host", Value: host}, {Key: "first_seen_flow", Value: flowID}}
	if flag != "" {
		obj = append(obj, pyjson.Pair{Key: "flag", Value: flag})
	}
	line, err := pyjson.MarshalLine(obj)
	if err != nil {
		return err
	}
	if err := s.appendLine(file, line); err != nil {
		return err
	}
	s.record(file, valueLine{Value: value, Host: host, FirstSeenFlow: flowID, Flag: flag})
	return nil
}

func (s *store) appendRun(manifest pyjson.Obj) error {
	line, err := pyjson.MarshalLine(manifest)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appendLine(runsFile, line)
}

func (s *store) appendLine(file string, line []byte) error {
	f := s.files[file]
	if f == nil {
		if err := os.MkdirAll(s.dir, 0o755); err != nil {
			return err
		}
		var err error
		f, err = os.OpenFile(filepath.Join(s.dir, file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		s.files[file] = f
	}
	_, err := f.Write(line)
	return err
}

func (s *store) writeProgress(obj pyjson.Obj) error {
	data, err := pyjson.Marshal(obj)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, progressFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, progressFile))
}

func (s *store) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.files {
		_ = f.Close()
	}
	s.files = map[string]*os.File{}
}

type snapshot struct {
	words []string
	cands []string
	flags map[string]string
	json  [][]key
}

func (s *store) snapshot(host string) snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := snapshot{words: s.words[host], cands: s.cands[host], flags: map[string]string{}}
	prefix := host + "\x00"
	for _, k := range s.cands[host] {
		if flag, ok := s.flags[dedupeKey(k, host)]; ok {
			snap.flags[k] = flag
		}
	}
	for _, id := range s.jsonOrder {
		if strings.HasPrefix(id, prefix) {
			snap.json = append(snap.json, s.jsonKeys[id])
		}
	}
	return snap
}
