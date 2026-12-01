package guess

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Where string

const (
	WhereURL     Where = "url"
	WhereBody    Where = "body"
	WhereCookies Where = "cookies"
	WhereHeaders Where = "headers"
)

type RunOptions struct {
	Where      Where
	Candidates []string
	BucketSize int
	Delay      time.Duration
	Progress   func(sent int)
}

type Discovery struct {
	Name     string   `json:"name"`
	Where    string   `json:"where"`
	Status   int      `json:"status"`
	Evidence Evidence `json:"evidence"`
}

type Evidence struct {
	RequestLine string `json:"request_line"`
	BodyExcerpt string `json:"body_excerpt"`
}

type RunResult struct {
	Discovered   []Discovery `json:"discovered"`
	RequestsSent int         `json:"requests_sent"`
	Notes        []string    `json:"notes,omitempty"`
	Cancelled    bool        `json:"cancelled,omitempty"`
}

func ValidWhere(w Where) bool {
	switch w {
	case WhereURL, WhereBody, WhereCookies, WhereHeaders:
		return true
	}
	return false
}

type Fingerprint struct {
	Status int
	Len    int
	SHA    string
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

// See ADR-0007.
type engine struct {
	sender     *Sender
	target     Target
	where      Where
	canary     string
	bucket     int
	delay      time.Duration
	sent       int
	baselines  []Fingerprint
	statusOnly bool
	pool       map[string]bool
	ctx        context.Context
	progress   func(sent int)
	suppressed int
	cancelled  bool
}

func RunGuess(ctx context.Context, sender *Sender, target Target, opts RunOptions) (RunResult, error) {
	switch opts.Where {
	case WhereURL, WhereBody, WhereCookies, WhereHeaders:
	default:
		return RunResult{}, fmt.Errorf("where must be one of url|body|cookies|headers, got %q", opts.Where)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e := &engine{
		sender:   sender,
		target:   target,
		where:    opts.Where,
		canary:   randAlpha(7),
		bucket:   opts.BucketSize,
		delay:    opts.Delay,
		pool:     make(map[string]bool, len(opts.Candidates)),
		ctx:      ctx,
		progress: opts.Progress,
	}
	for _, n := range opts.Candidates {
		e.pool[n] = true
	}
	if e.bucket <= 0 {
		e.bucket = 1024
	}
	if err := e.recordBaselines(); err != nil {
		return RunResult{}, err
	}
	var out []Discovery
	for i := 0; i < len(opts.Candidates); {
		if e.cancelled {
			break
		}
		end := min(i+e.bucket, len(opts.Candidates))
		e.probeChunk(opts.Candidates[i:end], &out)
		i = end
	}
	var notes []string
	if e.statusOnly {
		notes = append(notes, e.baselineNote())
	}
	if e.suppressed > 0 && len(out) == 0 {
		notes = append(notes, fmt.Sprintf("%d probe responses matched same-shape junk controls; reflected-only input is not reported as discovered", e.suppressed))
	}
	if e.cancelled {
		notes = append(notes, fmt.Sprintf("cancelled after %d requests", e.sent))
	}
	return RunResult{Discovered: out, RequestsSent: e.sent, Notes: notes, Cancelled: e.cancelled}, nil
}

func (e *engine) recordBaselines() error {
	for range 4 {
		if e.cancelled || len(e.baselines) >= 2 {
			break
		}
		resp, err := e.send(nil)
		if err == nil {
			e.baselines = append(e.baselines, maskedFingerprint(resp, nil))
		}
	}
	if !e.cancelled && len(e.baselines) < 2 {
		return fmt.Errorf("target %s did not return two baseline responses", e.target.BaseURL())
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

func (e *engine) send(mutate func(*http.Request)) (Response, error) {
	if err := e.ctx.Err(); err != nil {
		e.cancelled = true
		return Response{}, err
	}
	if e.delay > 0 {
		time.Sleep(e.delay)
	}
	e.sent++
	resp, err := e.sender.Send(e.ctx, e.target, mutate)
	if e.progress != nil {
		e.progress(e.sent)
	}
	return resp, err
}

type probeResult struct {
	fp      Fingerprint
	resp    Response
	line    string
	differs bool
	ok      bool
}

func badStatus(code int) bool {
	switch code {
	case http.StatusBadRequest, http.StatusRequestURITooLong,
		http.StatusRequestHeaderFieldsTooLarge, http.StatusRequestEntityTooLarge:
		return true
	}
	return false
}

func (e *engine) probe(names []string) probeResult {
	var line string
	resp, err := e.send(func(req *http.Request) {
		e.inject(req, names)
		line = req.Method + " " + req.URL.RequestURI()
	})
	if err != nil || badStatus(resp.Status) {
		return probeResult{}
	}
	junk := make([]string, len(names))
	used := make(map[string]bool, len(names))
	for i, n := range names {
		junk[i] = junkFor(n, e.pool, used)
	}
	ctl, err := e.send(func(req *http.Request) {
		e.inject(req, junk)
	})
	if err != nil || badStatus(ctl.Status) {
		return probeResult{}
	}
	tokens := append(append([]string{}, names...), junk...)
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

func (e *engine) probeChunk(chunk []string, out *[]Discovery) {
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

func (e *engine) bisect(chunk []string, pr probeResult, out *[]Discovery) {
	if len(chunk) == 1 {
		*out = append(*out, Discovery{
			Name:     chunk[0],
			Where:    string(e.where),
			Status:   pr.fp.Status,
			Evidence: Evidence{RequestLine: pr.line, BodyExcerpt: excerpt(pr.resp.Body)},
		})
		return
	}
	mid := len(chunk) / 2
	for _, half := range [2][]string{chunk[:mid], chunk[mid:]} {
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

func (e *engine) inject(req *http.Request, names []string) {
	switch e.where {
	case WhereURL:
		for _, n := range names {
			req.URL.RawQuery += "&" + url.QueryEscape(n) + "=" + url.QueryEscape(e.canary)
		}
	case WhereHeaders:
		for _, n := range names {
			req.Header[n] = []string{e.canary}
		}
	case WhereCookies:
		existing := req.Header.Get("Cookie")
		pairs := make([]string, 0, len(names))
		for _, n := range names {
			pairs = append(pairs, n+"="+e.canary)
		}
		joined := strings.Join(pairs, "; ")
		if existing != "" {
			joined = existing + "; " + joined
		}
		req.Header.Set("Cookie", joined)
	case WhereBody:
		e.injectBody(req, names)
	}
}

func (e *engine) injectBody(req *http.Request, names []string) {
	contentType := req.Header.Get("Content-Type")
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	if strings.Contains(contentType, "json") {
		var obj map[string]any
		if err := json.Unmarshal(body, &obj); err != nil {
			return
		}
		for _, n := range names {
			obj[n] = e.canary
		}
		if obj != nil {
			body, _ = json.Marshal(obj)
		}
	} else {
		form := string(body)
		for _, n := range names {
			if form != "" {
				form += "&"
			}
			form += n + "=" + e.canary
		}
		if contentType == "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		body = []byte(form)
	}
	req.Body = io.NopCloser(strings.NewReader(string(body)))
	req.ContentLength = int64(len(body))
	bodyCopy := body
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(string(bodyCopy))), nil
	}
}
