package scanner

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

// See ADR-0034, ADR-0052, ADR-0045, ADR-0065.
const (
	evidenceDetailMax = 200
	memoBudgetBytes   = 8 << 20
	memoMaxEntries    = 1024

	responseBody    = "response_body"
	responseDOM     = "response_dom"
	responseJSON    = "response_json"
	responseHeaders = "response_headers"
	requestQuery    = "request_query"
	requestHeaders  = "request_headers"
)

type dedupeKey struct {
	ruleID string
	host   string
	digest [32]byte
}

type pendingFinding struct {
	finding Finding
	dedupe  *dedupeKey
}

type pendingBatch struct {
	epoch    *rulesetEpoch
	findings []pendingFinding
}

type arrival struct {
	rec   flowstore.Record
	epoch *rulesetEpoch
	seq   int
	cap   flowstore.Captured
}

type Scanner struct {
	dataDir      string
	findingsPath string
	index        *flowIndex
	retain       flowstore.Retainer

	buildMu sync.Mutex
	rules   []*Rule
	serial  int
	epoch   atomic.Pointer[rulesetEpoch]

	queueMu sync.Mutex
	queue   []arrival
	seq     int
	notify  chan struct{}

	orderMu sync.Mutex
	drained sync.Cond
	nextSeq int
	pending map[int]pendingBatch

	laneMu      sync.Mutex
	laneCond    *sync.Cond
	lanesClosed bool
}

type lane struct {
	queue []int
}

type laneEntry struct {
	lane  *lane
	rules []int
}

func New(dataDir string) *Scanner {
	s := &Scanner{
		dataDir:      dataDir,
		findingsPath: filepath.Join(dataDir, "scanner", "findings.jsonl"),
		notify:       make(chan struct{}, 1),
		pending:      map[int]pendingBatch{},
		nextSeq:      1,
		index:        newFlowIndex(dataDir),
		retain:       flowstore.Retainer{Max: 64 << 20},
	}
	s.drained.L = &s.orderMu
	s.laneCond = sync.NewCond(&s.laneMu)
	s.epoch.Store(newRulesetEpoch(nil, 0))
	return s
}

func (s *Scanner) Flush() {
	s.queueMu.Lock()
	last := s.seq
	s.queueMu.Unlock()
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	for s.nextSeq <= last {
		s.drained.Wait()
	}
}

func (s *Scanner) Observe(rec flowstore.Record) {
	s.ObserveCaptured(rec, nil)
}

func (s *Scanner) ObserveCaptured(rec flowstore.Record, cap *flowstore.Captured) {
	s.index.add(rec)
	a := arrival{rec: rec, epoch: s.epoch.Load()}
	if cap != nil {
		a.cap = s.retain.Keep(*cap)
	}
	s.queueMu.Lock()
	s.seq++
	a.seq = s.seq
	s.queue = append(s.queue, a)
	s.laneMu.Lock()
	for _, entry := range a.epoch.lanes {
		entry.lane.queue = append(entry.lane.queue, a.seq)
	}
	s.laneMu.Unlock()
	s.queueMu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *Scanner) Register(rules ...*Rule) error {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	for _, r := range rules {
		if r == nil {
			return errors.New("scanner: nil rule")
		}
		if err := r.ensureCompiled(); err != nil {
			return err
		}
	}
	ids := make(map[string]bool, len(rules))
	for _, r := range rules {
		ids[r.ID] = true
	}
	kept := make([]*Rule, 0, len(s.rules)+len(rules))
	for _, r := range s.rules {
		if !ids[r.ID] {
			kept = append(kept, r)
		}
	}
	s.rules = append(kept, rules...)
	s.serial++
	s.epoch.Store(newRulesetEpoch(s.rules, s.serial))
	return nil
}

func (s *Scanner) Deregister(ids ...string) {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	drop := make(map[string]bool, len(ids))
	for _, id := range ids {
		drop[id] = true
	}
	kept := s.rules[:0:0]
	for _, r := range s.rules {
		if !drop[r.ID] {
			kept = append(kept, r)
		}
	}
	s.rules = kept
	s.serial++
	s.epoch.Store(newRulesetEpoch(s.rules, s.serial))
}

func (s *Scanner) Rules() []*Rule {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	return append([]*Rule(nil), s.rules...)
}

func (s *Scanner) MemoStats() (entries, bytes int) {
	return s.epoch.Load().memo.stats()
}

func workerCount() int {
	n := runtime.NumCPU() - 1
	return max(1, min(n, 4))
}

func (s *Scanner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range workerCount() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.worker(ctx)
		}()
	}
	<-ctx.Done()
	s.laneMu.Lock()
	s.lanesClosed = true
	s.laneCond.Broadcast()
	s.laneMu.Unlock()
	wg.Wait()
}

func (s *Scanner) worker(ctx context.Context) {
	for {
		a, ok := s.pop()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-s.notify:
			}
			continue
		}
		findings := s.scanRecord(a, a.epoch)
		s.retain.Release(a.cap)
		s.commit(a.seq, a.epoch, findings)
		if ctx.Err() != nil {
			return
		}
	}
}

func (s *Scanner) pop() (arrival, bool) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	if len(s.queue) == 0 {
		return arrival{}, false
	}
	a := s.queue[0]
	s.queue[0] = arrival{}
	s.queue = s.queue[1:]
	return a, true
}

func (s *Scanner) commit(seq int, epoch *rulesetEpoch, findings []pendingFinding) {
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	s.pending[seq] = pendingBatch{epoch: epoch, findings: findings}
	for {
		batch, ok := s.pending[s.nextSeq]
		if !ok {
			return
		}
		delete(s.pending, s.nextSeq)
		s.nextSeq++
		for i := range batch.findings {
			pf := &batch.findings[i]
			if pf.dedupe != nil {
				if _, seen := batch.epoch.emitted[*pf.dedupe]; seen {
					continue
				}
			}
			if s.emit(&pf.finding) && pf.dedupe != nil {
				batch.epoch.emitted[*pf.dedupe] = struct{}{}
			}
		}
		s.drained.Broadcast()
	}
}

type rulesetEpoch struct {
	rules        []*Rule
	serial       int
	hasScan      bool
	structural   bool
	fast         *fastScan
	layout       [][]int
	corpusLayout [][]int
	scansBody    bool
	memo         *memo
	emitted      map[dedupeKey]struct{}
	lanes        []*laneEntry
}

func newRulesetEpoch(rules []*Rule, serial int) *rulesetEpoch {
	e := &rulesetEpoch{rules: rules, serial: serial, memo: newMemo(), emitted: map[dedupeKey]struct{}{}}
	var flat []*Pattern
	for _, r := range rules {
		c := r.compiled
		var row []int
		for _, p := range c.body {
			row = append(row, len(flat))
			flat = append(flat, p)
		}
		e.layout = append(e.layout, row)
		var crow []int
		for _, p := range c.corpus {
			crow = append(crow, len(flat))
			flat = append(flat, p)
		}
		e.corpusLayout = append(e.corpusLayout, crow)
		e.hasScan = e.hasScan || r.Scan != nil
		e.structural = e.structural || c.structural()
	}
	e.fast = newFastScan(flat)
	e.scansBody = len(flat) > 0 || e.structural
	byKey := map[any]*laneEntry{}
	for index, r := range rules {
		if r.Scan == nil || r.Serial == nil {
			continue
		}
		entry, ok := byKey[r.Serial]
		if !ok {
			entry = &laneEntry{lane: &lane{}}
			byKey[r.Serial] = entry
			e.lanes = append(e.lanes, entry)
		}
		entry.rules = append(entry.rules, index)
	}
	return e
}

func (s *Scanner) laneEnter(l *lane, seq int) bool {
	s.laneMu.Lock()
	defer s.laneMu.Unlock()
	for len(l.queue) == 0 || l.queue[0] != seq {
		if s.lanesClosed {
			return false
		}
		s.laneCond.Wait()
	}
	return !s.lanesClosed
}

func (s *Scanner) laneRelease(l *lane, seq int) {
	s.laneMu.Lock()
	defer s.laneMu.Unlock()
	if len(l.queue) > 0 && l.queue[0] == seq {
		l.queue = l.queue[1:]
	}
	s.laneCond.Broadcast()
}

type memoEntry struct {
	key   any
	value any
	size  int
}

type memo struct {
	mu    sync.Mutex
	stage map[any]*list.Element
	scan  map[any]*list.Element
	lru   list.List
	bytes int
}

func newMemo() *memo {
	return &memo{stage: map[any]*list.Element{}, scan: map[any]*list.Element{}}
}

func (m *memo) get(table map[any]*list.Element, key any) (any, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	el, ok := table[key]
	if !ok {
		return nil, false
	}
	m.lru.MoveToFront(el)
	return el.Value.(*memoEntry).value, true
}

func (m *memo) put(table map[any]*list.Element, key any, value any, size int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if size > memoBudgetBytes {
		return
	}
	if old, ok := table[key]; ok {
		m.bytes -= old.Value.(*memoEntry).size
		m.lru.Remove(old)
	}
	el := m.lru.PushFront(&memoEntry{key: key, value: value, size: size})
	table[key] = el
	m.bytes += size
	for m.lru.Len() > memoMaxEntries || m.bytes > memoBudgetBytes {
		last := m.lru.Back()
		if last == nil {
			return
		}
		entry := last.Value.(*memoEntry)
		if _, isStage := entry.key.(stageKey); isStage {
			delete(m.stage, entry.key)
		} else {
			delete(m.scan, entry.key)
		}
		m.lru.Remove(last)
		m.bytes -= entry.size
	}
}

func (m *memo) stats() (entries, bytes int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lru.Len(), m.bytes
}

type stageKey struct {
	epoch  int
	digest [32]byte
	mode   string
}

type scanKey struct {
	epoch  int
	digest [32]byte
	facet  DatasetFacet
	rule   int
}

type bodyStage struct {
	err          error
	bodyEvidence [][]Evidence
	structural   [][]Evidence
	corpusSpans  [][][]Span
}

func (s *Scanner) scanRecord(a arrival, epoch *rulesetEpoch) []pendingFinding {
	rec := a.rec
	flowID := rec.ID
	view := NewFlowView(s.dataDir, rec)
	view.cap = a.cap
	view.index = s.index
	needStage, mode := epoch.bodyStagePlan(view)
	var digest []byte
	if needStage || epoch.hasScan {
		digest = s.bodyDigest(view)
	}
	var stage *bodyStage
	if needStage {
		stage = s.bodyStage(view, epoch, digest, mode)
	} else {
		stage = emptyBodyStage(len(epoch.rules))
	}
	type scanResult struct {
		ran     bool
		failed  bool
		outcome scanOutcome
	}
	js := make([]scanResult, len(epoch.rules))
	run := func(index int) {
		rule := epoch.rules[index]
		js[index] = scanResult{ran: true}
		err := guard(func() error {
			var err error
			js[index].outcome, err = s.scanRule(rule, view, epoch, digest, index, stage)
			return err
		})
		if err != nil {
			slog.Error("scanner rule failed; skipped", "rule", rule.ID, "flow", flowID, "err", err)
			js[index] = scanResult{ran: true, failed: true}
		}
	}
	for _, entry := range epoch.lanes {
		if !s.laneEnter(entry.lane, a.seq) {
			break
		}
		for _, index := range entry.rules {
			run(index)
		}
		s.laneRelease(entry.lane, a.seq)
	}
	var findings []pendingFinding
	addFinding := func(f Finding, dedupable bool) {
		f.Host = rec.Host
		f.Path = rec.Path
		var dk *dedupeKey
		if dedupable && len(digest) == sha256.Size && IsBodyOnlyEvidence(f.Evidence) {
			k := dedupeKey{ruleID: f.RuleID, host: f.Host, digest: bytesToDigest(digest)}
			dk = &k
		}
		findings = append(findings, pendingFinding{finding: f, dedupe: dk})
	}
	for index, rule := range epoch.rules {
		if !js[index].ran && rule.Scan != nil {
			run(index)
		}
		if js[index].ran {
			if js[index].failed {
				continue
			}
			if js[index].outcome.handled {
				for _, f := range js[index].outcome.found {
					addFinding(f, js[index].outcome.pure)
				}
				continue
			}
		}
		var evidence []Evidence
		err := guard(func() error {
			var err error
			evidence, err = s.match(rule, view, stage, index)
			return err
		})
		if err != nil {
			slog.Error("scanner rule failed; skipped", "rule", rule.ID, "flow", flowID, "err", err)
			continue
		}
		if len(evidence) > 0 {
			addFinding(Finding{RuleID: rule.ID, FlowID: flowID, Severity: rule.Severity, Title: rule.Title, Evidence: evidence, Refs: rule.Refs}, true)
		}
	}
	return findings
}

func IsBodyOnlyEvidence(ev []Evidence) bool {
	if len(ev) == 0 {
		return false
	}
	for _, e := range ev {
		switch e.Where {
		case responseBody, responseDOM, responseJSON:
		default:
			return false
		}
	}
	return true
}

func guard(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return fn()
}

func (s *Scanner) bodyDigest(view *FlowView) []byte {
	if view.rec.BodyFile == nil {
		return nil
	}
	if view.rec.BodySHA256 != nil && *view.rec.BodySHA256 != "" {
		if d, err := hex.DecodeString(*view.rec.BodySHA256); err == nil && len(d) == sha256.Size {
			var sum [32]byte
			copy(sum[:], d)
			return sum[:]
		}
		slog.Warn("flow: malformed body_sha256; falling back to re-hash", "flow", view.rec.ID)
	}
	f, err := os.Open(filepath.Join(s.dataDir, filepath.FromSlash(*view.rec.BodyFile)))
	if err != nil {
		return nil
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil
	}
	return h.Sum(nil)
}

func emptyBodyStage(n int) *bodyStage {
	return &bodyStage{
		bodyEvidence: make([][]Evidence, n),
		structural:   make([][]Evidence, n),
		corpusSpans:  make([][][]Span, n),
	}
}

func (e *rulesetEpoch) bodyStagePlan(view *FlowView) (needStage bool, mode string) {
	if !e.scansBody {
		return false, ""
	}
	needBody := false
	needStructural := false
	for _, r := range e.rules {
		c := r.compiled
		if r.Scan != nil && len(c.corpus) > 0 {
			needBody = true
		}
		if len(c.body) == 0 && !c.structural() {
			continue
		}
		if !passesGates(r, view) {
			continue
		}
		if len(c.body) > 0 {
			needBody = true
		}
		if c.structural() {
			needStructural = true
		}
		if needBody && (!e.structural || needStructural) {
			break
		}
	}
	if needStructural {
		ct, _ := view.ContentType()
		suffix := ""
		if view.rec.BodyFile != nil {
			suffix = filepath.Ext(*view.rec.BodyFile)
		}
		mode = bodyMode(ct, suffix)
	}
	return needBody || mode != "", mode
}

func (s *Scanner) bodyStage(view *FlowView, epoch *rulesetEpoch, digest []byte, mode string) *bodyStage {
	if digest != nil {
		key := stageKey{epoch: epoch.serial, digest: bytesToDigest(digest), mode: mode}
		if cached, ok := epoch.memo.get(epoch.memo.stage, key); ok {
			return cached.(*bodyStage)
		}
		stage := s.computeStage(view, epoch, mode)
		epoch.memo.put(epoch.memo.stage, key, stage, stageSize(stage))
		return stage
	}
	return s.computeStage(view, epoch, mode)
}

func bytesToDigest(b []byte) [32]byte {
	var d [32]byte
	copy(d[:], b)
	return d
}

func (s *Scanner) computeStage(view *FlowView, epoch *rulesetEpoch, mode string) *bodyStage {
	stage := &bodyStage{corpusSpans: make([][][]Span, len(epoch.rules))}
	text, err := view.Body()
	switch {
	case errors.Is(err, ErrNotStored):
	case err != nil:
		stage.err = err
		return stage
	default:
	}
	present := err == nil
	off := newOffsets(text)
	var spans [][]byteSpan
	if present && len(epoch.fast.pats) > 0 {
		if spans, err = epoch.fast.findAll(text); err != nil {
			stage.err = err
			return stage
		}
	}
	var in *structuralInput
	if present && epoch.structural && mode != "" {
		if in, err = prepareStructural(mode, text); err != nil {
			stage.err = err
			return stage
		}
		defer in.close()
	}
	for i, rule := range epoch.rules {
		c := rule.compiled
		stage.bodyEvidence = append(stage.bodyEvidence, ruleBodyEvidence(c.body, epoch.layout[i], text, present, spans, off))
		if in != nil {
			ev, err := in.evidence(c)
			if err != nil {
				stage.err = err
				return stage
			}
			stage.structural = append(stage.structural, ev)
		} else {
			stage.structural = append(stage.structural, nil)
		}
		if len(epoch.corpusLayout[i]) > 0 {
			row := make([][]Span, len(epoch.corpusLayout[i]))
			for j, db := range epoch.corpusLayout[i] {
				if spans != nil {
					row[j] = spansToRunes(spans[db], off)
				}
			}
			stage.corpusSpans[i] = row
		}
	}
	return stage
}

func ruleBodyEvidence(patterns []*Pattern, layout []int, text string, present bool, spans [][]byteSpan, off *offsets) []Evidence {
	if len(patterns) == 0 || !present {
		return nil
	}
	var evidence []Evidence
	for k, pattern := range patterns {
		if spans == nil {
			ev, err := patternEvidence([]*Pattern{pattern}, text, responseBody, off)
			if err != nil {
				continue
			}
			evidence = append(evidence, ev...)
			continue
		}
		for _, b := range spans[layout[k]] {
			evidence = append(evidence, Evidence{Where: responseBody, Offset: off.toRune(b.start), Detail: clipRunes(text[b.start:b.end], evidenceDetailMax)})
		}
	}
	return evidence
}

func spansToRunes(spans []byteSpan, off *offsets) []Span {
	out := make([]Span, 0, len(spans))
	for _, b := range spans {
		out = append(out, Span{off.toRune(b.start), off.toRune(b.end)})
	}
	return out
}

type scanOutcome struct {
	found   []Finding
	handled bool
	pure    bool
}

func (s *Scanner) scanRule(rule *Rule, view *FlowView, epoch *rulesetEpoch, digest []byte, index int, stage *bodyStage) (scanOutcome, error) {
	if rule.Scan == nil {
		return scanOutcome{}, nil
	}
	bodySpans := stage.corpusSpans[index]
	if digest == nil {
		findings, err := rule.Scan(view, bodySpans)
		return scanOutcome{found: findings, handled: findings != nil}, err
	}
	key := scanKey{epoch: epoch.serial, digest: bytesToDigest(digest), facet: view.DatasetFacet(), rule: index}
	if cached, ok := epoch.memo.get(epoch.memo.scan, key); ok {
		flowID := view.rec.ID
		out := make([]Finding, len(cached.([]Finding)))
		for i, f := range cached.([]Finding) {
			out[i] = f
			out[i].FlowID = flowID
		}
		return scanOutcome{found: out, handled: true, pure: true}, nil
	}
	prev := view.beginTrack()
	findings, err := rule.Scan(view, bodySpans)
	reads := view.endTrack(prev)
	if err != nil {
		return scanOutcome{handled: true}, err
	}
	pure := view.datasetPure(reads)
	if findings != nil && pure {
		epoch.memo.put(epoch.memo.scan, key, findings, findingsSize(findings))
	}
	return scanOutcome{found: findings, handled: findings != nil, pure: pure}, nil
}

func (s *Scanner) match(rule *Rule, view *FlowView, stage *bodyStage, index int) ([]Evidence, error) {
	c := rule.compiled
	browser := view.IsBrowser()
	query, reqHeaders := c.query, c.reqHeaders
	if rule.RequestBrowserOnly && !browser {
		query, reqHeaders = nil, nil
	}
	matches := len(c.body)+len(c.headers)+len(query)+len(reqHeaders)+len(c.ast)+len(c.dom)+len(c.json) > 0
	if !matches {
		return nil, nil
	}
	if !passesGates(rule, view) {
		return nil, nil
	}
	evidence, err := responseEvidence(rule, view, stage, index)
	if err != nil {
		return nil, err
	}
	request, err := requestEvidence(query, reqHeaders, view)
	if err != nil {
		return nil, err
	}
	return append(evidence, request...), nil
}

func passesGates(rule *Rule, view *FlowView) bool {
	rec := view.rec
	if len(rule.Schemes) > 0 && !containsString(rule.Schemes, rec.Scheme) {
		return false
	}
	if len(rule.Statuses) > 0 && (rec.StatusCode == nil || !containsInt(rule.Statuses, *rec.StatusCode)) {
		return false
	}
	if len(rule.ContentTypes) > 0 {
		ct, err := view.ContentType()
		if err != nil {
			return false
		}
		if !contentTypeMatches(rule.ContentTypes, ct) {
			return false
		}
	}
	if rule.BrowserOnly {
		return view.IsBrowser()
	}
	return true
}

func contentTypeMatches(specs []string, actual string) bool {
	mime := strings.ToLower(strings.TrimSpace(strings.SplitN(actual, ";", 2)[0]))
	if mime == "" {
		return false
	}
	for _, spec := range specs {
		if strings.HasPrefix(mime, spec) {
			return true
		}
	}
	return false
}

func responseEvidence(rule *Rule, view *FlowView, stage *bodyStage, index int) ([]Evidence, error) {
	c := rule.compiled
	var evidence []Evidence
	if len(c.body) > 0 {
		if stage.err != nil {
			return nil, stage.err
		}
		evidence = append(evidence, stage.bodyEvidence[index]...)
	}
	if len(c.headers) > 0 {
		headers, err := view.ResponseHeaders()
		if err == nil {
			ev, err := patternEvidence(c.headers, headers, responseHeaders, newOffsets(headers))
			if err != nil {
				return nil, err
			}
			evidence = append(evidence, ev...)
		} else if !errors.Is(err, ErrNotStored) {
			return nil, err
		}
	}
	if c.structural() {
		if stage.err != nil {
			return nil, stage.err
		}
		evidence = append(evidence, stage.structural[index]...)
	}
	return evidence, nil
}

func requestEvidence(query, reqHeaders []*Pattern, view *FlowView) ([]Evidence, error) {
	var evidence []Evidence
	if len(query) > 0 {
		pairs, err := view.RequestQuery()
		if err == nil {
			items := make([]evidenceItem, len(pairs))
			for i, p := range pairs {
				items[i] = evidenceItem{Text: p.Name, Detail: p.Name + "=" + p.Value}
			}
			ev, err := pairEvidence(query, items, requestQuery)
			if err != nil {
				return nil, err
			}
			evidence = append(evidence, ev...)
		} else if !errors.Is(err, ErrNotStored) {
			return nil, err
		}
	}
	if len(reqHeaders) > 0 {
		headers, err := view.RequestHeaders()
		if err == nil {
			items := make([]evidenceItem, len(headers))
			for i, h := range headers {
				line := h.Name + ": " + h.Value
				items[i] = evidenceItem{Text: line, Detail: line}
			}
			ev, err := pairEvidence(reqHeaders, items, requestHeaders)
			if err != nil {
				return nil, err
			}
			evidence = append(evidence, ev...)
		} else if !errors.Is(err, ErrNotStored) {
			return nil, err
		}
	}
	return evidence, nil
}

type evidenceItem struct {
	Text   string
	Detail string
}

func patternEvidence(patterns []*Pattern, text, where string, off *offsets) ([]Evidence, error) {
	var evidence []Evidence
	var rt runeText
	for _, p := range patterns {
		if !p.PassesGates(text) {
			continue
		}
		spans, err := p.findAllByte(text, &rt)
		if err != nil {
			return nil, err
		}
		for _, b := range spans {
			evidence = append(evidence, Evidence{Where: where, Offset: off.toRune(b.start), Detail: clipRunes(text[b.start:b.end], evidenceDetailMax)})
		}
	}
	return evidence, nil
}

func pairEvidence(patterns []*Pattern, items []evidenceItem, where string) ([]Evidence, error) {
	var evidence []Evidence
	for index, item := range items {
		for _, p := range patterns {
			m, err := p.Search(item.Text)
			if err != nil {
				return nil, err
			}
			if m != nil {
				evidence = append(evidence, Evidence{Where: where, Offset: index, Detail: clipRunes(item.Detail, evidenceDetailMax)})
			}
		}
	}
	return evidence, nil
}

func (s *Scanner) emit(f *Finding) bool {
	line, err := pyjson.MarshalLine(pyjson.Obj{
		{Key: "rule_id", Value: f.RuleID},
		{Key: "flow_id", Value: f.FlowID},
		{Key: "host", Value: f.Host},
		{Key: "path", Value: f.Path},
		{Key: "severity", Value: string(f.Severity)},
		{Key: "title", Value: f.Title},
		{Key: "evidence", Value: evidenceJSON(f.Evidence)},
		{Key: "refs", Value: refsJSON(f.Refs)},
	})
	if err == nil {
		err = s.appendFinding(line)
	}
	if err != nil {
		slog.Error("scanner could not record finding for rule; skipped", "rule", f.RuleID, "err", err)
		return false
	}
	return true
}

func (s *Scanner) appendFinding(line []byte) error {
	if err := os.MkdirAll(filepath.Dir(s.findingsPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(s.findingsPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(line)
	return err
}

func evidenceJSON(evidence []Evidence) []any {
	out := make([]any, len(evidence))
	for i, e := range evidence {
		out[i] = pyjson.Obj{{Key: "where", Value: e.Where}, {Key: "offset", Value: e.Offset}, {Key: "detail", Value: e.Detail}}
	}
	return out
}

func refsJSON(refs []string) []any {
	out := make([]any, len(refs))
	for i, r := range refs {
		out[i] = r
	}
	return out
}

func evidenceEntryBytes(e Evidence) int {
	return 64 + len(e.Where) + len(e.Detail)
}

func stageSize(stage *bodyStage) int {
	size := 128
	for _, perRule := range stage.bodyEvidence {
		for _, e := range perRule {
			size += evidenceEntryBytes(e)
		}
	}
	for _, perRule := range stage.structural {
		for _, e := range perRule {
			size += evidenceEntryBytes(e)
		}
	}
	for _, perRule := range stage.corpusSpans {
		for _, spans := range perRule {
			size += 32 * len(spans)
		}
	}
	return size
}

func findingsSize(findings []Finding) int {
	size := 96 * len(findings)
	for _, f := range findings {
		size += 64 + len(f.RuleID) + len(f.FlowID) + len(f.Title)
		for _, ref := range f.Refs {
			size += len(ref)
		}
		for _, e := range f.Evidence {
			size += evidenceEntryBytes(e)
		}
	}
	return size
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
