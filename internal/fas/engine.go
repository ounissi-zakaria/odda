package fas

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/httpx"
	"github.com/ounissi-zakaria/odda/internal/request"
)

type Where string

const (
	WhereURL     Where = "url"
	WhereBody    Where = "body"
	WhereCookies Where = "cookies"
	WhereHeaders Where = "headers"
)

func (w Where) valid() bool {
	switch w {
	case WhereURL, WhereBody, WhereCookies, WhereHeaders:
		return true
	}
	return false
}

type wafKey struct {
	status int
	sha    string
}

type discovery struct {
	Name     string
	Where    string
	Status   int
	Evidence evidence
	waf      wafKey
}

type evidence struct {
	RequestLine string
	BodyExcerpt string
}

type replayRequest struct {
	method  string
	target  string
	headers httpx.Headers
	body    []byte
}

func parseReplayRequest(raw []byte) (*replayRequest, error) {
	head := flowstore.SplitHead(raw)
	req, err := httpx.ParseRequestHead(head)
	if err != nil {
		return nil, err
	}
	headers := req.Headers.Clone()
	headers.Remove("Content-Length")
	headers.Remove("Transfer-Encoding")
	headers.Remove("Accept-Encoding")
	return &replayRequest{method: req.Method, target: req.Target, headers: headers, body: raw[len(head):]}, nil
}

// See ADR-0046.
func (r *replayRequest) flippedGet() *replayRequest {
	f := &replayRequest{method: "GET", target: r.target, headers: r.headers.Clone()}
	if len(r.body) == 0 {
		return f
	}
	if ct, _ := r.headers.Get("Content-Type"); mediaType(ct) == "application/x-www-form-urlencoded" {
		sep := "?"
		if strings.Contains(r.target, "?") {
			sep = "&"
		}
		f.target += sep + string(r.body)
	}
	f.headers.Remove("Content-Type")
	return f
}

func (r *replayRequest) build(t request.Target, where Where, cands []candidate, busterName, busterValue, canary string) (raw []byte, line string) {
	path, query, _ := strings.Cut(r.target, "?")
	query = appendQuery(query, busterName+"="+busterValue)
	headers := r.headers.Clone()
	var bodyCands []candidate
	cookies := ""
	for _, c := range cands {
		v := c.value
		if v == "" {
			v = canary
		}
		switch where {
		case WhereURL:
			query = appendQuery(query, url.QueryEscape(c.name)+"="+url.QueryEscape(v))
		case WhereHeaders:
			headers.Set(c.name, v)
		case WhereCookies:
			if cookies != "" {
				cookies += "; "
			}
			cookies += c.name + "=" + v
		case WhereBody:
			bodyCands = append(bodyCands, candidate{name: c.name, value: v})
		}
	}
	if cookies != "" {
		if existing := strings.Join(headers.GetAll("Cookie"), "; "); existing != "" {
			cookies = existing + "; " + cookies
		}
		headers.Set("Cookie", cookies)
	}
	body := r.body
	if len(bodyCands) > 0 {
		body = injectBody(&headers, body, bodyCands)
	}
	if _, ok := headers.Get("Host"); !ok {
		headers.Add("Host", authority(t))
	}
	if len(body) > 0 || (r.method != "GET" && r.method != "HEAD") {
		headers.Set("Content-Length", strconv.Itoa(len(body)))
	}
	target := path
	if query != "" {
		target += "?" + query
	}
	return httpx.FormatRequestHead(r.method, target, "HTTP/1.1", headers, body), r.method + " " + target
}

func appendQuery(query, pair string) string {
	if query != "" {
		return query + "&" + pair
	}
	return pair
}

func injectBody(headers *httpx.Headers, body []byte, cands []candidate) []byte {
	contentType, _ := headers.Get("Content-Type")
	if strings.Contains(contentType, "json") {
		var obj map[string]any
		if err := json.Unmarshal(body, &obj); err != nil {
			return body
		}
		for _, c := range cands {
			obj[c.name] = c.value
		}
		if obj != nil {
			body, _ = json.Marshal(obj)
		}
		return body
	}
	form := string(body)
	for _, c := range cands {
		if form != "" {
			form += "&"
		}
		form += c.name + "=" + c.value
	}
	if contentType == "" {
		headers.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return []byte(form)
}

// See ADR-0046.
type Fingerprint struct {
	Status int
	Len    int
	SHA    string
}

type Response struct {
	Status      int
	Body        []byte
	BusterName  string
	BusterValue string
}

type RunOptions struct {
	Where      Where
	Candidates []candidate
	BucketSize int
	Delay      time.Duration
	Progress   func(sent int)
}

type runOutcome struct {
	runID      string
	sent       int
	discovered []discovery
	notes      []string
	cancelled  bool
}

func fingerprint(r Response) Fingerprint {
	sum := sha256.Sum256(r.Body)
	return Fingerprint{Status: r.Status, Len: len(r.Body), SHA: hex.EncodeToString(sum[:])}
}

var maskToken = []byte{0}

func maskedFingerprint(r Response, names []string) Fingerprint {
	body := r.Body
	body = bytes.ReplaceAll(body, []byte(r.BusterName), maskToken)
	body = bytes.ReplaceAll(body, []byte(r.BusterValue), maskToken)
	for _, n := range names {
		body = bytes.ReplaceAll(body, []byte(n), maskToken)
	}
	sum := sha256.Sum256(body)
	return Fingerprint{Status: r.Status, Len: len(body), SHA: hex.EncodeToString(sum[:])}
}

func reflectsInput(body []byte, canary string, names []string) bool {
	if bytes.Contains(body, []byte(canary)) {
		return true
	}
	for _, n := range names {
		if bytes.Contains(body, []byte(n)) {
			return true
		}
	}
	return false
}

func randAlpha(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = 'a' + b[i]%26
	}
	return string(b)
}

func randHex() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func junkFor(name string, pool, used map[string]bool) string {
	j := name
	for range 9 {
		candidate := randAlpha(len(name))
		if !pool[candidate] && !used[candidate] && candidate != name {
			j = candidate
			break
		}
	}
	used[j] = true
	return j
}

// See ADR-0046.
type engine struct {
	replayer    *request.ReplayClient
	target      request.Target
	req         *replayRequest
	where       Where
	canary      string
	bucket      int
	delay       time.Duration
	sent        int
	baselines   []Fingerprint
	statusOnly  bool
	pool        map[string]bool
	ctx         context.Context
	progress    func(sent int)
	suppressed  int
	wafControls int
	cancelled   bool
}

func runGuess(ctx context.Context, rp *request.ReplayClient, t request.Target, req *replayRequest, opts RunOptions) (runOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	e := &engine{
		replayer: rp,
		target:   t,
		req:      req,
		where:    opts.Where,
		canary:   randAlpha(7),
		bucket:   opts.BucketSize,
		delay:    opts.Delay,
		pool:     make(map[string]bool, len(opts.Candidates)),
		ctx:      ctx,
		progress: opts.Progress,
	}
	for _, c := range opts.Candidates {
		e.pool[c.name] = true
	}
	if e.bucket <= 0 {
		e.bucket = 1024
	}
	if err := e.recordBaselines(); err != nil {
		return runOutcome{sent: e.sent}, err
	}
	var out []discovery
	for i := 0; i < len(opts.Candidates); {
		if e.cancelled {
			break
		}
		end := min(i+e.bucket, len(opts.Candidates))
		e.probeChunk(opts.Candidates[i:end], &out)
		i = end
	}
	var notes []string
	out, wafNotes := suppressWAFClusters(out)
	if e.statusOnly {
		notes = append(notes, e.baselineNote())
	}
	notes = append(notes, wafNotes...)
	if e.wafControls > 0 {
		notes = append(notes, fmt.Sprintf("suppressed %d rejection responses matching diverse junk controls", e.wafControls))
	}
	if e.suppressed > 0 && len(out) == 0 {
		notes = append(notes, fmt.Sprintf("%d probe responses matched same-shape junk controls; reflected-only input is not reported as discovered", e.suppressed))
	}
	if e.cancelled {
		notes = append(notes, fmt.Sprintf("cancelled after %d requests", e.sent))
	}
	return runOutcome{discovered: out, sent: e.sent, notes: notes, cancelled: e.cancelled}, nil
}

func (e *engine) recordBaselines() error {
	for range 4 {
		if e.cancelled || len(e.baselines) >= 2 {
			break
		}
		resp, _, err := e.send(nil)
		if err == nil {
			e.baselines = append(e.baselines, maskedFingerprint(resp, nil))
		}
	}
	if !e.cancelled && len(e.baselines) < 2 {
		return fmt.Errorf("target %s%s did not return two baseline responses", baseURL(e.target), e.req.target)
	}
	if !e.cancelled {
		e.statusOnly = e.baselines[0] != e.baselines[1]
	}
	return nil
}

func (e *engine) baselineNote() string {
	if e.baselines[0].Status != e.baselines[1].Status {
		return fmt.Sprintf("baseline replays returned status codes %d and %d: the target rewrites every response, so probes are compared by status code only and even status-level discoveries are unreliable on this flow", e.baselines[0].Status, e.baselines[1].Status)
	}
	return "baseline replays differ from each other: the target rewrites every response, so probes are compared by status code only; body-level differences are unrecoverable on this flow"
}

func (e *engine) send(cands []candidate) (Response, string, error) {
	if err := e.ctx.Err(); err != nil {
		e.cancelled = true
		return Response{}, "", err
	}
	if e.delay > 0 {
		time.Sleep(e.delay)
	}
	e.sent++
	busterName, busterValue := "fas_"+randHex(), randHex()
	raw, line := e.req.build(e.target, e.where, cands, busterName, busterValue, e.canary)
	resp, _, err := e.replayer.Send(e.ctx, e.target, raw)
	if e.progress != nil {
		e.progress(e.sent)
	}
	if err != nil {
		return Response{}, "", err
	}
	return Response{Status: resp.StatusCode, Body: resp.DecodeBody(), BusterName: busterName, BusterValue: busterValue}, line, nil
}

type probeResult struct {
	fp      Fingerprint
	resp    Response
	line    string
	differs bool
	ok      bool
}

const (
	wafClusterMin = 3
	wafSampleMax  = 5
)

func badStatus(code int) bool {
	switch code {
	case http.StatusBadRequest, http.StatusRequestURITooLong,
		http.StatusRequestHeaderFieldsTooLarge, http.StatusRequestEntityTooLarge,
		http.StatusNotImplemented:
		return true
	}
	return false
}

func isRejectionStatus(code int) bool {
	return code == http.StatusForbidden || code == http.StatusTooManyRequests
}

func suppressWAFClusters(in []discovery) ([]discovery, []string) {
	counts := map[wafKey][]string{}
	var order []wafKey
	for _, d := range in {
		if d.waf.status == 0 {
			continue
		}
		if _, seen := counts[d.waf]; !seen {
			order = append(order, d.waf)
		}
		counts[d.waf] = append(counts[d.waf], d.Name)
	}
	suppressed := map[wafKey]bool{}
	var notes []string
	for _, k := range order {
		names := counts[k]
		if len(names) < wafClusterMin {
			continue
		}
		suppressed[k] = true
		sample := names
		if len(sample) > wafSampleMax {
			sample = sample[:wafSampleMax]
		}
		if k.sha == "" {
			notes = append(notes, fmt.Sprintf("suppressed %d candidates returning %d rejection (WAF/allowlist block); sample: %s", len(names), k.status, strings.Join(sample, ", ")))
		} else {
			notes = append(notes, fmt.Sprintf("suppressed %d candidates returning identical %d rejection (WAF/allowlist block); sample: %s", len(names), k.status, strings.Join(sample, ", ")))
		}
	}
	if len(suppressed) == 0 {
		return in, nil
	}
	out := make([]discovery, 0, len(in))
	for _, d := range in {
		if suppressed[d.waf] {
			continue
		}
		out = append(out, d)
	}
	return out, notes
}

func shapeMatchedJunk(name string) string {
	b := make([]byte, len(name))
	_, _ = rand.Read(b)
	out := make([]byte, len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z':
			out[i] = 'A' + b[i]%26
		case c >= 'a' && c <= 'z':
			out[i] = 'a' + b[i]%26
		case c >= '0' && c <= '9':
			out[i] = '0' + b[i]%10
		default:
			out[i] = c
		}
	}
	return string(out)
}

func (e *engine) matchesDiverseJunkControl(cand candidate, wk wafKey) bool {
	controls := []string{
		"item" + randAlpha(4) + "1",
		"Value" + randAlpha(4) + "9",
	}
	if shaped := shapeMatchedJunk(cand.name); shaped != cand.name && !e.pool[shaped] {
		controls = append([]string{shaped}, controls...)
	}
	for _, name := range controls {
		if e.cancelled {
			return false
		}
		resp, _, err := e.send([]candidate{{name: name, value: cand.value}})
		if err != nil || resp.Status != wk.status {
			continue
		}
		if e.statusOnly || maskedFingerprint(resp, []string{name}).SHA == wk.sha {
			return true
		}
	}
	return false
}

func (e *engine) probe(cands []candidate) probeResult {
	resp, line, err := e.send(cands)
	if err != nil || badStatus(resp.Status) {
		return probeResult{}
	}
	junk := make([]candidate, len(cands))
	used := make(map[string]bool, len(cands))
	for i, c := range cands {
		junk[i] = candidate{name: junkFor(c.name, e.pool, used), value: c.value}
	}
	ctl, _, err := e.send(junk)
	if err != nil || badStatus(ctl.Status) {
		return probeResult{}
	}
	tokens := make([]string, 0, 2*len(cands))
	names := make([]string, 0, len(cands))
	for _, c := range cands {
		names = append(names, c.name)
		tokens = append(tokens, c.name)
	}
	for _, c := range junk {
		tokens = append(tokens, c.name)
	}
	if e.statusOnly {
		if resp.Status == ctl.Status {
			return probeResult{ok: true}
		}
		return probeResult{fp: fingerprint(resp), resp: resp, line: line, differs: true, ok: true}
	}
	fp := maskedFingerprint(resp, tokens)
	if fp == maskedFingerprint(ctl, tokens) {
		if reflectsInput(resp.Body, e.canary, names) {
			e.suppressed++
		}
		return probeResult{ok: true}
	}
	return probeResult{fp: fp, resp: resp, line: line, differs: true, ok: true}
}

func (e *engine) probeChunk(chunk []candidate, out *[]discovery) {
	if e.cancelled || len(chunk) == 0 {
		return
	}
	pr := e.probe(chunk)
	if !pr.ok {
		if len(chunk) == 1 {
			return
		}
		if len(chunk) >= e.bucket {
			e.bucket = len(chunk) / 2
			if e.bucket < 1 {
				e.bucket = 1
			}
		}
		mid := len(chunk) / 2
		e.probeChunk(chunk[:mid], out)
		e.probeChunk(chunk[mid:], out)
		return
	}
	if pr.differs {
		e.bisect(chunk, pr, out)
	}
}

func (e *engine) bisect(chunk []candidate, pr probeResult, out *[]discovery) {
	if len(chunk) == 1 {
		var wk wafKey
		if isRejectionStatus(pr.fp.Status) {
			wk.status = pr.fp.Status
			if !e.statusOnly {
				wk.sha = maskedFingerprint(pr.resp, []string{chunk[0].name}).SHA
			}
			if e.matchesDiverseJunkControl(chunk[0], wk) {
				e.wafControls++
				return
			}
		}
		*out = append(*out, discovery{
			Name:     chunk[0].name,
			Where:    string(e.where),
			Status:   pr.fp.Status,
			Evidence: evidence{RequestLine: pr.line, BodyExcerpt: excerpt(pr.resp.Body)},
			waf:      wk,
		})
		return
	}
	mid := len(chunk) / 2
	for _, half := range [2][]candidate{chunk[:mid], chunk[mid:]} {
		if len(half) == 0 || e.cancelled {
			continue
		}
		hpr := e.probe(half)
		if hpr.ok && hpr.differs {
			e.bisect(half, hpr, out)
		}
	}
}

func excerpt(body []byte) string {
	if len(body) > 80 {
		body = body[:80]
	}
	return string(body)
}

func isH2(responseHead []byte) bool {
	first, _, _ := strings.Cut(string(responseHead), "\r\n")
	return first != "" && !strings.HasPrefix(first, "HTTP/1.")
}

func contentTypeFrom(responseHead []byte) string {
	_, headers, err := httpx.ParseHead(flowstore.SplitHead(responseHead))
	if err != nil {
		return ""
	}
	return mediaType(headers.ContentType())
}
