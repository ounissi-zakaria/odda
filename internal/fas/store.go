// See ADR-0046.
package fas

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"log/slog"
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

type seenDigest [2]uint64

type store struct {
	dir       string
	mu        sync.Mutex
	files     map[string]*os.File
	seeds     [2]maphash.Seed
	seen      map[string]map[seenDigest]struct{}
	cands     map[string][]string
	flags     map[string]string
	jsonKeys  map[string][]key
	jsonOrder []string
}

func newStore(dir string) (*store, error) {
	s := &store{
		dir:      dir,
		files:    map[string]*os.File{},
		seeds:    [2]maphash.Seed{maphash.MakeSeed(), maphash.MakeSeed()},
		seen:     map[string]map[seenDigest]struct{}{},
		cands:    map[string][]string{},
		flags:    map[string]string{},
		jsonKeys: map[string][]key{},
	}
	for _, f := range valueFiles {
		s.seen[f] = map[seenDigest]struct{}{}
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

func forEachValueLine(path string, needle []byte, strict bool, fn func(valueLine)) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && (len(needle) == 0 || bytes.Contains(trimmed, needle)) {
			var rec valueLine
			if uerr := json.Unmarshal(trimmed, &rec); uerr != nil {
				if strict {
					return uerr
				}
			} else {
				fn(rec)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

func (s *store) load(file string) error {
	err := forEachValueLine(filepath.Join(s.dir, file), nil, true, func(rec valueLine) {
		s.record(file, rec)
	})
	if err != nil {
		return fmt.Errorf("%s: bad line: %w", file, err)
	}
	return nil
}

func dedupeKey(value, host string) string { return value + "\x00" + host }

func (s *store) keyHash(value, host string) seenDigest {
	var out seenDigest
	for i, seed := range s.seeds {
		var h maphash.Hash
		h.SetSeed(seed)
		_, _ = h.WriteString(value)
		_ = h.WriteByte(0)
		_, _ = h.WriteString(host)
		out[i] = h.Sum64()
	}
	return out
}

func (s *store) record(file string, rec valueLine) {
	s.seen[file][s.keyHash(rec.Value, rec.Host)] = struct{}{}
	if file == candidatesFile {
		s.cands[rec.Host] = append(s.cands[rec.Host], rec.Value)
		if rec.Flag != "" {
			s.flags[dedupeKey(rec.Value, rec.Host)] = rec.Flag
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
	if _, seen := s.seen[file][s.keyHash(value, host)]; seen {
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

func (s *store) loadHostWords(host string) []string {
	needle, _ := pyjson.Marshal(host)
	if bytes.ContainsRune(needle, '\\') {
		needle = nil
	}
	var out []string
	if err := forEachValueLine(filepath.Join(s.dir, wordsFile), needle, false, func(rec valueLine) {
		if rec.Host == host {
			out = append(out, rec.Value)
		}
	}); err != nil {
		slog.Warn("fas: reading words.jsonl", "host", host, "err", err)
	}
	return out
}

func (s *store) snapshot(host string) snapshot {
	s.mu.Lock()
	cands := append([]string(nil), s.cands[host]...)
	flags := map[string]string{}
	prefix := host + "\x00"
	for _, k := range cands {
		if flag, ok := s.flags[dedupeKey(k, host)]; ok {
			flags[k] = flag
		}
	}
	var jsonGroups [][]key
	for _, id := range s.jsonOrder {
		if strings.HasPrefix(id, prefix) {
			jsonGroups = append(jsonGroups, s.jsonKeys[id])
		}
	}
	s.mu.Unlock()
	return snapshot{words: s.loadHostWords(host), cands: cands, flags: flags, json: jsonGroups}
}
