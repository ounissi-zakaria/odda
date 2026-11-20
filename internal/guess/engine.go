package guess

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Where picks the injection surface of a guess run.
type Where string

const (
	WhereURL     Where = "url"
	WhereBody    Where = "body"
	WhereCookies Where = "cookies"
	WhereHeaders Where = "headers"
)

// RunOptions is one guess run's shape.
type RunOptions struct {
	Where      Where
	Candidates []string
	BucketSize int           // names per request; 0 → default 1024
	Delay      time.Duration // pause between sends
}

// Discovery is one Candidate confirmed by a differing response.
type Discovery struct {
	Name     string   `json:"name"`
	Where    string   `json:"where"`
	Status   int      `json:"status"`
	Evidence Evidence `json:"evidence"`
}

// Evidence is the compact proof kept per Discovery: the mutated request
// line and an excerpt of the response that differed.
type Evidence struct {
	RequestLine string `json:"request_line"`
	BodyExcerpt string `json:"body_excerpt"`
}

// RunResult is what a guess run reports.
type RunResult struct {
	Discovered   []Discovery `json:"discovered"`
	RequestsSent int         `json:"requests_sent"`
}

// ValidWhere reports whether w names a guessable injection surface.
func ValidWhere(w Where) bool {
	switch w {
	case WhereURL, WhereBody, WhereCookies, WhereHeaders:
		return true
	}
	return false
}

// Fingerprint is the diffing identity of a response.
type Fingerprint struct {
	Status int
	Len    int
	SHA    string
}

func fingerprint(r Response) Fingerprint {
	sum := sha256.Sum256(r.Body)
	return Fingerprint{Status: r.Status, Len: len(r.Body), SHA: hex.EncodeToString(sum[:])}
}

type engine struct {
	sender    *Sender
	target    Target
	where     Where
	canary    string
	bucket    int
	delay     time.Duration
	sent      int
	baselines []Fingerprint
}

// RunGuess executes one guess run: two baselines, then every bucket of
// Candidates in one request; a response whose fingerprint matches no
// baseline is binary-searched down to the single responsible name.
// Sends dial direct (ADR-0001) and carry a fresh cache-buster.
func RunGuess(sender *Sender, target Target, opts RunOptions) (RunResult, error) {
	switch opts.Where {
	case WhereURL, WhereBody, WhereCookies, WhereHeaders:
	default:
		return RunResult{}, fmt.Errorf("where must be one of url|body|cookies|headers, got %q", opts.Where)
	}
	e := &engine{
		sender: sender,
		target: target,
		where:  opts.Where,
		canary: canaryValue(),
		bucket: opts.BucketSize,
		delay:  opts.Delay,
	}
	if e.bucket <= 0 {
		e.bucket = 1024
	}
	if err := e.recordBaselines(); err != nil {
		return RunResult{}, err
	}
	var out []Discovery
	for i := 0; i < len(opts.Candidates); {
		end := min(i+e.bucket, len(opts.Candidates))
		chunk := opts.Candidates[i:end]
		e.probeChunk(chunk, &out)
		i = end
	}
	return RunResult{Discovered: out, RequestsSent: e.sent}, nil
}

func (e *engine) recordBaselines() error {
	// two good baselines, up to four attempts: one flaky send should
	// not kill the run, but zero-or-one tells us nothing stable to
	// diff against.
	for range 4 {
		if len(e.baselines) >= 2 {
			break
		}
		resp, err := e.send(nil)
		if err == nil {
			e.baselines = append(e.baselines, fingerprint(resp))
		}
	}
	if len(e.baselines) < 2 {
		return fmt.Errorf("target %s did not return two baseline responses", e.target.BaseURL())
	}
	return nil
}

func (e *engine) send(mutate func(*http.Request)) (Response, error) {
	if e.delay > 0 {
		time.Sleep(e.delay)
	}
	e.sent++
	return e.sender.Send(e.target, mutate)
}
func (e *engine) interesting(fp Fingerprint) bool {
	for _, b := range e.baselines {
		if fp == b {
			return false
		}
	}
	return true
}

// probeResult is one bucket send's outcome, kept whole so the
// singleton path can record discovery evidence.
type probeResult struct {
	fp   Fingerprint
	resp Response
	line string // the mutated request line
	ok   bool
}

// probe sends one bucket of names and reports its fingerprint, or
// ok=false when the send failed or the server rejected the bulk size.
func (e *engine) probe(names []string) probeResult {
	var line string
	resp, err := e.send(func(req *http.Request) {
		e.inject(req, names)
		line = req.Method + " " + req.URL.RequestURI()
	})
	if err != nil {
		return probeResult{}
	}
	switch resp.Status {
	case http.StatusBadRequest, http.StatusRequestURITooLong,
		http.StatusRequestHeaderFieldsTooLarge, http.StatusRequestEntityTooLarge:
		return probeResult{}
	}
	return probeResult{fp: fingerprint(resp), resp: resp, line: line, ok: true}
}

// probeChunk probes a bucket; when the server rejects the size it
// halves (shrinking the run's bucket) and retries each half. A
// differing fingerprint is binary-searched for the responsible name.
func (e *engine) probeChunk(chunk []string, out *[]Discovery) {
	if len(chunk) == 0 {
		return
	}
	pr := e.probe(chunk)
	if !pr.ok {
		if len(chunk) == 1 {
			return // this name alone breaks the server: skip it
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
	if e.interesting(pr.fp) {
		e.bisect(chunk, pr, out)
	}
}

// bisect narrows a differing bucket to the single name that caused it.
// A differing singleton is confirmed by a fresh baseline re-send: if
// the solo response also matches the fresh baseline, the difference
// was drift, not this name. Halves that both differ are both followed;
// a chunk that differed but whose halves don't (an interaction effect)
// is dropped.
func (e *engine) bisect(chunk []string, pr probeResult, out *[]Discovery) {
	if len(chunk) == 1 {
		if fresh, err := e.send(nil); err == nil && pr.fp == fingerprint(fresh) {
			return
		}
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
		if len(half) == 0 {
			continue
		}
		hpr := e.probe(half)
		if hpr.ok && e.interesting(hpr.fp) {
			e.bisect(half, hpr, out)
		}
	}
}

// excerpt is the first 80 bytes of a response body, kept for the
// discovery evidence.
func excerpt(body []byte) string {
	if len(body) > 80 {
		body = body[:80]
	}
	return string(body)
}

// inject adds every name with the run's canary value at the run's
// injection surface.
func (e *engine) inject(req *http.Request, names []string) {
	switch e.where {
	case WhereURL:
		q := req.URL.Query()
		for _, n := range names {
			q.Set(n, e.canary)
		}
		req.URL.RawQuery = q.Encode()
	case WhereHeaders:
		// write names verbatim: Go's Header.Set would canonicalize
		// lowercase candidates into Title-Case on the wire.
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

// injectBody appends names to a urlencoded body, or as top-level keys
// of a JSON object body; a JSON body that does not parse is left alone
// (those names then cost one harmless request).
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

func canaryValue() string {
	b := make([]byte, 7)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = 'a' + b[i]%26
	}
	return string(b)
}
