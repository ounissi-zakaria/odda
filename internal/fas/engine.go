package fas

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/url"
	"sort"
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
	sig    string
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

type Response struct {
	Status      int
	HeaderCount int
	Body        []byte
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

// See ADR-0046.
var diffKeywords = [][]byte{
	[]byte(`","`),
	[]byte("true"),
	[]byte("false"),
	[]byte("null"),
	[]byte(`""`),
	[]byte("[]"),
	[]byte("</html>"),
	[]byte("error"),
	[]byte("exception"),
	[]byte("invalid"),
	[]byte("warning"),
	[]byte("stack"),
	[]byte("sql syntax"),
	[]byte("divisor"),
	[]byte("divide"),
	[]byte("ora-"),
	[]byte("division"),
	[]byte("infinity"),
	[]byte("<script"),
	[]byte("<div"),
}

type responsePrint map[string]int

func fingerprintOf(r Response, canary string) responsePrint {
	p := make(responsePrint, 9+len(diffKeywords)+1)
	p["status"] = r.Status
	p["headers"] = r.HeaderCount
	p["length"] = len(r.Body)
	p["newlines"] = bytes.Count(r.Body, []byte{'\n'})
	p["spaces"] = bytes.Count(r.Body, []byte{' '})
	p["tags"] = bytes.Count(r.Body, []byte{'<'})
	p["equals"] = bytes.Count(r.Body, []byte{'='})
	p["words"] = countWords(r.Body)
	p["start"] = startSignature(r.Body)
	norm := normalizeBodyForKeywords(r.Body)
	if canary != "" {
		p["kw:canary"] = bytes.Count(norm, []byte(strings.ToLower(canary)))
	}
	for _, kw := range diffKeywords {
		p["kw:"+string(kw)] = bytes.Count(norm, kw)
	}
	return p
}

func (p responsePrint) clone() responsePrint {
	out := make(responsePrint, len(p))
	for k, v := range p {
		out[k] = v
	}
	return out
}

func (p responsePrint) intersect(other responsePrint) {
	for k, v := range p {
		if ov, ok := other[k]; !ok || ov != v {
			delete(p, k)
		}
	}
}

func (p responsePrint) matches(other responsePrint) bool {
	for k, v := range p {
		if ov, ok := other[k]; !ok || ov != v {
			return false
		}
	}
	return true
}

func printsDisagree(a, b responsePrint) bool {
	for k, av := range a {
		if bv, ok := b[k]; ok && av != bv {
			return true
		}
	}
	return false
}

var bodyStructureKeys = []string{"length", "newlines", "spaces", "tags", "equals", "words", "start"}

func (p responsePrint) noBodyStructure() bool {
	for _, k := range bodyStructureKeys {
		if _, ok := p[k]; ok {
			return false
		}
	}
	return true
}

func (p responsePrint) signature() string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(';')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(strconv.Itoa(p[k]))
	}
	return b.String()
}

func countWords(body []byte) int {
	n := 0
	inWord := false
	for _, c := range body {
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			inWord = false
		} else if !inWord {
			inWord = true
			n++
		}
	}
	return n
}

func startSignature(body []byte) int {
	body = bytes.TrimLeft(body, " \t\r\n")
	token := "[blank]"
	if len(body) > 0 {
		if body[0] == '<' {
			end := 1
			for end < len(body) && body[end] != ' ' && body[end] != '\n' && body[end] != '\r' && body[end] != '>' {
				end++
			}
			token = string(body[:end])
		} else {
			token = "text"
		}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(token))
	return int(h.Sum32())
}

func normalizeBodyForKeywords(body []byte) []byte {
	out := make([]byte, 0, len(body))
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '\\' && i+1 < len(body) {
			next := body[i+1]
			switch next {
			case '/', '"', '\\':
				out = append(out, next)
				i++
				continue
			case 'u':
				if i+5 < len(body) {
					if v, err := strconv.ParseUint(string(body[i+2:i+6]), 16, 16); err == nil && v < 128 {
						b := byte(v)
						if b >= 'A' && b <= 'Z' {
							b += 'a' - 'A'
						}
						out = append(out, b)
						i += 5
						continue
					}
				}
			}
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out = append(out, c)
	}
	return out
}

func reflectsInput(body []byte, canary string, names []string) bool {
	if canary != "" && bytes.Contains(body, []byte(canary)) {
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

func permuteName(name string, where Where, pool, used map[string]bool) string {
	build := func(suffix string) string {
		if where != WhereHeaders && strings.HasSuffix(name, "]") {
			base := name
			arraySuffix := ""
			if strings.HasSuffix(base, "[]") {
				base = base[:len(base)-2]
				arraySuffix = "[]"
			}
			if strings.HasSuffix(base, "]") {
				return base[:len(base)-1] + suffix + "]" + arraySuffix
			}
			return base + suffix + arraySuffix
		}
		return name + suffix
	}
	p := build(randAlpha(6))
	for range 9 {
		if !pool[p] && !used[p] && p != name {
			break
		}
		p = build(randAlpha(6))
	}
	used[p] = true
	return p
}

func chunkNames(cands []candidate) []string {
	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.name
	}
	return out
}

// See ADR-0046.
type engine struct {
	replayer     *request.ReplayClient
	target       request.Target
	req          *replayRequest
	where        Where
	canary       string
	bucket       int
	delay        time.Duration
	sent         int
	base         responsePrint
	baseStatuses []int
	statusOnly   bool
	pool         map[string]bool
	ctx          context.Context
	progress     func(sent int)
	suppressed   int
	wafControls  int
	cancelled    bool
}

const (
	wafClusterMin = 3
	wafSampleMax  = 5
	verifyRounds  = 3
)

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
	if e.statusOnly || len(e.baseStatuses) > 1 {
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

func (e *engine) freshJunk(n int) string {
	for range 9 {
		name := randAlpha(n)
		if !e.pool[name] {
			return name
		}
	}
	return randAlpha(n)
}

func (e *engine) recordBaselines() error {
	specs := [][]int{{1}, {4}, {6}, {9}, {16}}
	if e.bucket > 1 {
		specs = append(specs, []int{6, 12})
	}
	seenStatus := map[int]bool{}
	good, failed := 0, 0
	for _, lens := range specs {
		if e.cancelled {
			return nil
		}
		cands := make([]candidate, len(lens))
		for i, n := range lens {
			cands[i] = candidate{name: e.freshJunk(n)}
		}
		resp, _, err := e.send(cands)
		if err != nil {
			failed++
			if failed >= 4 && good < 2 {
				break
			}
			continue
		}
		good++
		if !seenStatus[resp.Status] {
			seenStatus[resp.Status] = true
			e.baseStatuses = append(e.baseStatuses, resp.Status)
		}
		p := fingerprintOf(resp, e.canary)
		if e.base == nil {
			e.base = p
		} else {
			e.base.intersect(p)
		}
	}
	if e.cancelled {
		return nil
	}
	if good < 2 {
		return fmt.Errorf("target %s did not return two baseline responses", targetURL(e.target, e.req.target))
	}
	e.statusOnly = e.base.noBodyStructure()
	return nil
}

func (e *engine) baselineNote() string {
	if len(e.base) == 0 {
		if len(e.baseStatuses) >= 2 {
			return fmt.Sprintf("baseline replays returned status codes %d and %d and retained no invariant attributes: discoveries are unreliable on this flow", e.baseStatuses[0], e.baseStatuses[1])
		}
		return "baseline replays retained no invariant attributes: discoveries are unreliable on this flow"
	}
	if len(e.baseStatuses) >= 2 {
		return fmt.Sprintf("baseline replays returned status codes %d and %d: status is unstable on this flow, so status-level differences are ignored", e.baseStatuses[0], e.baseStatuses[1])
	}
	return "baseline replays differ in body structure: probes rely on status, headers, and keyword counts only; structural body differences are unrecoverable on this flow"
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
	return Response{
		Status:      resp.StatusCode,
		HeaderCount: len(resp.Headers),
		Body:        resp.DecodeBody(),
	}, line, nil
}

func (e *engine) permuteChunk(cands []candidate) []candidate {
	out := make([]candidate, len(cands))
	used := make(map[string]bool, len(cands))
	for i, c := range cands {
		out[i] = candidate{name: permuteName(c.name, e.where, e.pool, used), value: c.value}
	}
	return out
}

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
		if k.sig == "" {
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

func (e *engine) matchesDiverseJunkControl(cand candidate, status int, probeAcc responsePrint) bool {
	controls := []string{
		"item" + randAlpha(4) + "1",
		"Value" + randAlpha(4) + "9",
	}
	for _, name := range controls {
		if e.cancelled {
			return false
		}
		resp, _, err := e.send([]candidate{{name: name, value: cand.value}})
		if err != nil || resp.Status != status {
			continue
		}
		if e.statusOnly || probeAcc.matches(fingerprintOf(resp, e.canary)) {
			return true
		}
	}
	return false
}

func (e *engine) splitChunk(chunk []candidate, out *[]discovery) {
	mid := len(chunk) / 2
	e.probeChunk(chunk[:mid], out)
	e.probeChunk(chunk[mid:], out)
}

func (e *engine) probeChunk(chunk []candidate, out *[]discovery) {
	if e.cancelled || len(chunk) == 0 {
		return
	}
	resp, _, err := e.send(chunk)
	if e.cancelled {
		return
	}
	if err != nil || badStatus(resp.Status) {
		if len(chunk) == 1 {
			return
		}
		if len(chunk) >= e.bucket {
			e.bucket = max(len(chunk)/2, 1)
		}
		e.splitChunk(chunk, out)
		return
	}
	p := fingerprintOf(resp, e.canary)
	if e.base.matches(p) {
		if reflectsInput(resp.Body, e.canary, chunkNames(chunk)) {
			e.suppressed++
		}
		return
	}

	confirm, confirmLine, err := e.send(chunk)
	if e.cancelled {
		return
	}
	ctlResp, _, cerr := e.send(e.permuteChunk(chunk))
	if e.cancelled {
		return
	}
	if err != nil || badStatus(confirm.Status) || cerr != nil || badStatus(ctlResp.Status) {
		if len(chunk) == 1 {
			return
		}
		e.splitChunk(chunk, out)
		return
	}

	confirmPrint := fingerprintOf(confirm, e.canary)
	ctlPrint := fingerprintOf(ctlResp, e.canary)
	localBase := e.base.clone()
	localBase.intersect(ctlPrint)

	if localBase.matches(confirmPrint) {
		if isRejectionStatus(confirm.Status) && ctlResp.Status == confirm.Status {
			if len(chunk) > 1 {
				e.splitChunk(chunk, out)
				return
			}
			e.wafControls++
			return
		}
		if resp.Status == confirm.Status && !isRejectionStatus(resp.Status) {
			e.base.intersect(p)
		}
		if reflectsInput(confirm.Body, e.canary, chunkNames(chunk)) {
			e.suppressed++
		}
		return
	}

	if len(chunk) > 1 {
		e.splitChunk(chunk, out)
		return
	}
	e.verifyLeaf(chunk[0], localBase, confirm, confirmLine, out)
}

func (e *engine) verifyLeaf(cand candidate, localBase responsePrint, initial Response, initialLine string, out *[]discovery) {
	probeAcc := fingerprintOf(initial, e.canary)
	ctlAcc := localBase.clone()
	for range verifyRounds {
		if e.cancelled {
			return
		}
		pr, line, err := e.send([]candidate{cand})
		if e.cancelled || err != nil || badStatus(pr.Status) {
			return
		}
		cr, _, cerr := e.send(e.permuteChunk([]candidate{cand}))
		if e.cancelled || cerr != nil || badStatus(cr.Status) {
			return
		}
		pp := fingerprintOf(pr, e.canary)
		cp := fingerprintOf(cr, e.canary)
		probeAcc.intersect(pp)
		ctlAcc.intersect(cp)
		if !printsDisagree(ctlAcc, probeAcc) {
			return
		}
		initial, initialLine = pr, line
	}

	var wk wafKey
	if isRejectionStatus(initial.Status) {
		if e.matchesDiverseJunkControl(cand, initial.Status, probeAcc) {
			e.wafControls++
			return
		}
		wk.status = initial.Status
		if !e.statusOnly && !probeAcc.noBodyStructure() {
			masked := initial
			masked.Body = bytes.ReplaceAll(initial.Body, []byte(cand.name), []byte{0})
			mp := fingerprintOf(masked, e.canary)
			mp.intersect(probeAcc)
			wk.sig = mp.signature()
		}
	}

	*out = append(*out, discovery{
		Name:     cand.name,
		Where:    string(e.where),
		Status:   initial.Status,
		Evidence: evidence{RequestLine: initialLine, BodyExcerpt: excerpt(initial.Body)},
		waf:      wk,
	})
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
