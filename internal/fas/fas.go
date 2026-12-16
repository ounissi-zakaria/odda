// See ADR-0046.
package fas

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
	"github.com/ounissi-zakaria/odda/internal/request"
)

var errBinaryBody = errors.New("binary body")

type GuessInput struct {
	FlowID        string
	Where         string
	Wordlists     []string
	MaxCandidates int
	Insecure      bool
	ProxyURL      string
	DelayMs       int
}

func (o runOutcome) payload() map[string]any {
	return map[string]any{
		"run_id":        o.runID,
		"requests_sent": o.sent,
		"discovered":    discoveryMaps(o.discovered),
		"notes":         notesValue(o.notes),
		"cancelled":     o.cancelled,
	}
}

// See ADR-0046.
type FAS struct {
	dataDir   string
	replays   func(request.ReplayOptions) *request.ReplayClient
	st        *store
	mu        sync.Mutex
	queue     []fasArrival
	head      int
	retain    flowstore.Retainer
	seenBody  map[string]bool
	bodySkips int
	wake      chan struct{}
	done      chan struct{}
	startOnce sync.Once
	stopOnce  sync.Once
}

func New(dataDir string, replays func(request.ReplayOptions) *request.ReplayClient) (*FAS, error) {
	st, err := newStore(filepath.Join(dataDir, "fas"))
	if err != nil {
		return nil, err
	}
	return &FAS{
		dataDir:  dataDir,
		replays:  replays,
		st:       st,
		seenBody: map[string]bool{},
		retain:   flowstore.Retainer{Max: 64 << 20},
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
	}, nil
}

type fasArrival struct {
	rec flowstore.Record
	cap flowstore.Captured
}

func (f *FAS) Observe(rec flowstore.Record) {
	f.ObserveCaptured(rec, nil)
}

func (f *FAS) ObserveCaptured(rec flowstore.Record, cap *flowstore.Captured) {
	a := fasArrival{rec: rec}
	if cap != nil {
		a.cap = f.retain.Keep(*cap)
	}
	f.mu.Lock()
	f.queue = append(f.queue, a)
	f.mu.Unlock()
	f.startOnce.Do(func() { go f.drain() })
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *FAS) Close() {
	f.stopOnce.Do(func() { close(f.done) })
	f.mu.Lock()
	f.mu.Unlock()
	f.st.close()
}

func (f *FAS) BodySkips() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodySkips
}

func (f *FAS) drain() {
	for {
		select {
		case <-f.done:
			return
		case <-f.wake:
		}
		for f.harvestNext() {
		}
	}
}

func (f *FAS) harvestNext() (ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer func() { _ = recover() }()
	if f.head >= len(f.queue) {
		f.queue, f.head = nil, 0
		return false
	}
	a := f.queue[f.head]
	f.queue[f.head] = fasArrival{}
	f.head++
	f.harvest(a)
	f.retain.Release(a.cap)
	return true
}

func (f *FAS) drainPending() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.head < len(f.queue) {
		a := f.queue[f.head]
		f.queue[f.head] = fasArrival{}
		f.head++
		f.harvest(a)
		f.retain.Release(a.cap)
	}
	f.queue, f.head = nil, 0
}

func (f *FAS) harvest(a fasArrival) {
	rec := a.rec
	if rec.HasError() || rec.WS {
		return
	}
	dir := filepath.Join(f.dataDir, flowstore.FlowsDirName, rec.ID)
	request := a.cap.Request
	if request == nil {
		var err error
		if request, err = os.ReadFile(filepath.Join(dir, "request")); err != nil {
			return
		}
	}
	host, id := rec.Host, rec.ID
	for _, w := range requestWords(request) {
		_ = f.st.appendWord(w, host, id)
	}
	for _, k := range requestKeys(request) {
		if validStructuralKey(k.name) {
			_ = f.st.appendCandidate(k, host, id)
		}
	}
	head := a.cap.Head
	if head == nil {
		head, _ = os.ReadFile(filepath.Join(dir, "response_headers"))
	}
	for _, w := range headWords(head) {
		_ = f.st.appendWord(w, host, id)
	}
	ct := contentTypeFrom(head)
	if !IsTexty(ct) || rec.BodyFile == nil {
		return
	}
	// See ADR-0046.
	bodyKey := ""
	if rec.BodySHA256 != nil {
		bodyKey = host + "\x00" + *rec.BodySHA256
	}
	if bodyKey != "" && f.seenBody[bodyKey] {
		f.bodySkips++
		return
	}
	body := a.cap.Body
	var err error
	if body != nil {
		if looksBinary(body) {
			err = errBinaryBody
		}
	} else {
		body, err = readTextBody(rec.BodyPath(f.dataDir))
	}
	if err != nil {
		if errors.Is(err, errBinaryBody) && bodyKey != "" {
			f.seenBody[bodyKey] = true
		}
		return
	}
	for _, w := range Words(body) {
		_ = f.st.appendWord(w, host, id)
	}
	keys := bodyKeys(ct, body)
	if json, ok := jsonBodyKeys(ct, body); ok && bodyKey != "" {
		f.st.addJSONKeys(bodyKey, json)
	}
	for _, k := range keys {
		if validStructuralKey(k.name) {
			_ = f.st.appendCandidate(k, host, id)
		}
	}
	for _, l := range LinksFromBody(ct, body) {
		_ = f.st.appendLink(l, host, id)
	}
	if len(body) > 0 && bodyKey != "" {
		f.seenBody[bodyKey] = true
	}
}

func readTextBody(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, binarySniffBytes)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	prefix := buf[:n]
	if looksBinary(prefix) {
		return nil, errBinaryBody
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return prefix, nil
	}
	rest, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(prefix)+len(rest))
	copy(out, prefix)
	copy(out[len(prefix):], rest)
	return out, nil
}

// See ADR-0046.
func (f *FAS) Guess(ctx context.Context, in GuessInput) (map[string]any, error) {
	where := Where(in.Where)
	if !where.valid() {
		return nil, errs.Param("where must be one of url|body|cookies|headers, got %q", in.Where)
	}
	rec, err := f.findFlow(in.FlowID)
	if err != nil {
		return nil, err
	}
	flow, err := flowstore.ReadFlow(f.dataDir, rec.ID)
	if err != nil {
		return nil, fmt.Errorf("flow %s: %w", in.FlowID, err)
	}
	req, err := parseReplayRequest(flow.Request)
	if err != nil {
		return nil, fmt.Errorf("flow %s: %w", in.FlowID, err)
	}
	var wordlists [][]string
	for _, path := range in.Wordlists {
		names, err := loadWordlist(path)
		if err != nil {
			return nil, err
		}
		wordlists = append(wordlists, names)
	}
	f.drainPending()

	target := request.Target{Scheme: rec.Scheme, Host: rec.Host, Port: rec.Port, IsH2: isH2(flow.ResponseHead)}
	replayer := f.replays(request.ReplayOptions{Insecure: in.Insecure, ProxyURL: in.ProxyURL})
	defer replayer.Close()

	start := time.Now()
	flipped, flippedSent := methodFlip(ctx, replayer, target, req)
	pool := buildPool(poolInput{
		where:     where,
		request:   flow.Request,
		respHead:  flow.ResponseHead,
		respBody:  flow.Body,
		respCT:    contentTypeFrom(flow.ResponseHead),
		flipped:   flipped,
		snap:      f.st.snapshot(rec.Host),
		wordlists: wordlists,
		max:       in.MaxCandidates,
	})

	runID := newRunID()
	running := pyjson.Obj{
		{Key: "run_id", Value: runID},
		{Key: "ts", Value: now()},
		{Key: "flow_id", Value: in.FlowID},
		{Key: "host", Value: rec.Host},
		{Key: "where", Value: string(where)},
		{Key: "candidates_count", Value: len(pool)},
		{Key: "status", Value: "running"},
	}
	if err := f.st.appendRun(running); err != nil {
		return nil, fmt.Errorf("run %s: running manifest not recorded: %w", runID, err)
	}

	result, err := runGuess(ctx, replayer, target, req, RunOptions{
		Where:      where,
		Candidates: pool,
		Delay:      time.Duration(in.DelayMs) * time.Millisecond,
		Progress: func(sent int) {
			if sent > 1 && sent%25 != 0 {
				return
			}
			_ = f.st.writeProgress(pyjson.Obj{
				{Key: "run_id", Value: runID},
				{Key: "where", Value: string(where)},
				{Key: "sent", Value: sent},
				{Key: "ts", Value: now()},
			})
		},
	})
	result.runID = runID
	if flippedSent {
		result.sent++
	}
	if err != nil {
		_ = f.st.appendRun(pyjson.Obj{
			{Key: "run_id", Value: runID},
			{Key: "ts", Value: now()},
			{Key: "status", Value: "error"},
			{Key: "error", Value: err.Error()},
		})
		return result.payload(), err
	}

	status := "ok"
	if result.cancelled {
		status = "cancelled"
	}
	manifest := pyjson.Obj{
		{Key: "run_id", Value: runID},
		{Key: "ts", Value: now()},
		{Key: "flow_id", Value: in.FlowID},
		{Key: "host", Value: rec.Host},
		{Key: "where", Value: string(where)},
		{Key: "wordlists", Value: stringList(in.Wordlists)},
		{Key: "max_candidates", Value: in.MaxCandidates},
		{Key: "insecure", Value: in.Insecure},
		{Key: "delay_ms", Value: in.DelayMs},
		{Key: "candidates_count", Value: len(pool)},
		{Key: "requests_sent", Value: result.sent},
		{Key: "duration_ms", Value: time.Since(start).Milliseconds()},
		{Key: "discovered", Value: discoveryObjs(result.discovered)},
		{Key: "notes", Value: notesValue(result.notes)},
		{Key: "status", Value: status},
	}
	if err := f.st.appendRun(manifest); err != nil {
		return result.payload(), fmt.Errorf("run %s: manifest not recorded: %w", runID, err)
	}
	_ = f.st.writeProgress(pyjson.Obj{
		{Key: "run_id", Value: runID},
		{Key: "where", Value: string(where)},
		{Key: "sent", Value: result.sent},
		{Key: "status", Value: status},
		{Key: "ts", Value: now()},
	})
	return result.payload(), nil
}

func methodFlip(ctx context.Context, rp *request.ReplayClient, t request.Target, req *replayRequest) ([]key, bool) {
	if req.method == "GET" {
		return nil, false
	}
	raw, _ := req.flippedGet().build(t, WhereURL, nil, "fas_"+randHex(), randHex(), "")
	resp, _, err := rp.Send(ctx, t, raw)
	if err != nil {
		return nil, false
	}
	return bodyKeys(mediaType(resp.Headers.ContentType()), resp.DecodeBody()), true
}

func (f *FAS) findFlow(flowID string) (flowstore.Record, error) {
	recs, err := flowstore.ReadRecords(f.dataDir)
	if err != nil {
		return flowstore.Record{}, fmt.Errorf("flows.jsonl: %w", err)
	}
	for _, rec := range recs {
		if rec.ID != flowID {
			continue
		}
		if rec.HasError() {
			return flowstore.Record{}, errs.Param("flow %s recorded a network error, nothing to guess against", flowID)
		}
		return rec, nil
	}
	return flowstore.Record{}, errs.Param("no flow %s in flows.jsonl", flowID)
}

func newRunID() string { return time.Now().UTC().Format("20060102T150405.000000000") }

func stringList(in []string) any {
	if in == nil {
		return nil
	}
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func notesValue(notes []string) any {
	if notes == nil {
		return nil
	}
	return stringList(notes)
}

func discoveryObjs(discovered []discovery) []any {
	out := make([]any, len(discovered))
	for i, d := range discovered {
		out[i] = pyjson.Obj{
			{Key: "name", Value: d.Name},
			{Key: "where", Value: d.Where},
			{Key: "status", Value: d.Status},
			{Key: "evidence", Value: pyjson.Obj{
				{Key: "request_line", Value: d.Evidence.RequestLine},
				{Key: "body_excerpt", Value: d.Evidence.BodyExcerpt},
			}},
		}
	}
	return out
}

func discoveryMaps(discovered []discovery) []map[string]any {
	out := make([]map[string]any, len(discovered))
	for i, d := range discovered {
		out[i] = map[string]any{
			"name":   d.Name,
			"where":  d.Where,
			"status": d.Status,
			"evidence": map[string]any{
				"request_line": d.Evidence.RequestLine,
				"body_excerpt": d.Evidence.BodyExcerpt,
			},
		}
	}
	return out
}

var (
	jsLinksMu sync.Mutex
	jsLinks   func(src []byte) []string
)

func SetJSLinks(fn func(src []byte) []string) {
	jsLinksMu.Lock()
	jsLinks = fn
	jsLinksMu.Unlock()
}

func callJSLinks(src []byte) []string {
	jsLinksMu.Lock()
	fn := jsLinks
	jsLinksMu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(src)
}
