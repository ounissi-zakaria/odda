package request

// See ADR-0019, ADR-0020, ADR-0061, ADR-0067.

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/httpx"
	up "github.com/ounissi-zakaria/odda/internal/upstream"
	"github.com/ounissi-zakaria/odda/internal/ws"
)

type SendOptions struct {
	FixContentLength bool
	Timeout          float64
	Insecure         bool
	Upstream         string
	WS               *ws.Registry
}

func Clone(w *flowstore.Writer, flowID, name string, force bool) (map[string]any, error) {
	reqDir, err := resolveNameDir(w, name, force)
	if err != nil {
		return nil, err
	}
	flowDir := filepath.Join(w.DataDir, flowstore.FlowsDirName, flowID)
	data, err := os.ReadFile(filepath.Join(flowDir, requestFilename))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errs.Param("Flow %s not found or has no request file", flowID)
		}
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(reqDir, requestFilename), data, 0o644); err != nil {
		return nil, err
	}
	metaBytes, err := os.ReadFile(filepath.Join(flowDir, metaFilename))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errs.Param("Flow %s has no meta.json sidecar. This flow was captured by an older odda version; re-capture it.", flowID)
		}
		return nil, err
	}
	var fields map[string]any
	if err := json.Unmarshal(metaBytes, &fields); err != nil {
		return nil, err
	}
	scheme, host := "https", ""
	if v, ok := fields["scheme"]; ok {
		scheme, _ = v.(string)
	}
	if v, ok := fields["host"]; ok {
		host, _ = v.(string)
	}
	port := 443
	if n, ok := pyIntValue(fields["port"]); ok {
		port = int(n)
	}
	if err := writeMeta(reqDir, &EditableMeta{Scheme: scheme, Host: host, Port: port, LineTerminator: crlf}); err != nil {
		return nil, err
	}
	return map[string]any{"name": name, "path": reqDir, "flow_id": flowID, "scheme": scheme, "host": host, "port": port}, nil
}

func New(w *flowstore.Writer, name, host, protocol string, port *int, lineTerminator []byte, force bool) (map[string]any, error) {
	scheme := strings.ToLower(protocol)
	if scheme != "http" && scheme != "https" {
		return nil, errs.Param("protocol must be 'http' or 'https', got %s", pyjson.Repr(protocol))
	}
	p := 443
	if scheme == "http" {
		p = 80
	}
	if port != nil {
		p = *port
	}
	reqDir, err := resolveNameDir(w, name, force)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(reqDir, requestFilename), nil, 0o644); err != nil {
		return nil, err
	}
	if err := writeMeta(reqDir, &EditableMeta{Scheme: scheme, Host: host, Port: p, LineTerminator: lineTerminator}); err != nil {
		return nil, err
	}
	return map[string]any{"name": name, "path": reqDir, "scheme": scheme, "host": host, "port": p}, nil
}

type loadedRequest struct {
	bytes  []byte
	parsed *ParsedRequest
	meta   *EditableMeta
	isH2   bool
	rmeta  flowstore.RequestMeta
}

func loadRequest(w *flowstore.Writer, name string, fixContentLength bool) (*loadedRequest, error) {
	base, err := requestsDir(w)
	if err != nil {
		return nil, err
	}
	reqDir := filepath.Join(base, name)
	meta, err := readMeta(reqDir)
	if err != nil {
		return nil, requestReadError(name, err)
	}
	requestBytes, err := os.ReadFile(filepath.Join(reqDir, requestFilename))
	if err != nil {
		return nil, requestReadError(name, err)
	}
	if len(requestBytes) == 0 {
		return nil, errs.Param("Request file is empty")
	}
	isH2 := looksLikeH2(requestBytes)
	lt := meta.LineTerminator
	if !isH2 {
		lt = crlf
	}
	parsed, err := parseRequest(requestBytes, lt)
	if err != nil {
		return nil, err
	}
	if fixContentLength {
		requestBytes = fixContentLengthBytes(requestBytes, lt)
		if parsed, err = parseRequest(requestBytes, lt); err != nil {
			return nil, err
		}
	}
	return &loadedRequest{
		bytes: requestBytes, parsed: parsed, meta: meta, isH2: isH2,
		rmeta: flowstore.RequestMeta{Method: parsed.Method, Scheme: meta.Scheme, Host: meta.Host, Port: meta.Port, Path: parsed.Path},
	}, nil
}

type prewritten struct {
	flowID string
	rmeta  flowstore.RequestMeta
}

func prewrite(w *flowstore.Writer, reqs ...*loadedRequest) ([]prewritten, error) {
	out := make([]prewritten, 0, len(reqs))
	for _, r := range reqs {
		flowID, err := w.AllocFlowID()
		if err != nil {
			return nil, err
		}
		if err := w.WriteRequest(flowID, r.bytes); err != nil {
			return nil, err
		}
		if err := w.WriteMeta(flowID, r.rmeta); err != nil {
			return nil, err
		}
		out = append(out, prewritten{flowID: flowID, rmeta: r.rmeta})
	}
	return out, nil
}

func seconds(timeout float64) time.Duration {
	return time.Duration(timeout * float64(time.Second))
}

func durationMS(start time.Time) float64 {
	return float64(time.Since(start)) / float64(time.Millisecond)
}

func strPtr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func intPtr(i *int) any {
	if i == nil {
		return nil
	}
	return *i
}

func floatPtr(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

func recordMap(rec flowstore.Record, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	m := map[string]any{
		"id": rec.ID, "method": rec.Method, "scheme": rec.Scheme, "host": rec.Host, "port": rec.Port, "path": rec.Path,
		"browser_id": strPtr(rec.BrowserID), "status_code": intPtr(rec.StatusCode), "total_duration_ms": floatPtr(rec.TotalDuration),
		"body_file": strPtr(rec.BodyFile), "error": strPtr(rec.Error),
	}
	if rec.Error == nil {
		m["body_sha256"] = strPtr(rec.BodySHA256)
	}
	if rec.WS {
		m["ws"] = true
	}
	return m, nil
}

func writeResponse(w *flowstore.Writer, flowID string, rmeta flowstore.RequestMeta, raw *RawResponse, start time.Time) (map[string]any, error) {
	return writeResponseWithWS(w, flowID, rmeta, raw, start, false)
}

func writeResponseWithWS(w *flowstore.Writer, flowID string, rmeta flowstore.RequestMeta, raw *RawResponse, start time.Time, isWS bool) (map[string]any, error) {
	dur := durationMS(start)
	rec, err := w.WriteResponse(flowstore.ResponseInput{
		FlowID: flowID, Meta: rmeta, StatusCode: raw.StatusCode, Head: raw.HeadersBytes,
		Body: httpx.DecodeContentEncoding(raw.BodyBytes, raw.ContentEncoding), HasBody: true,
		ContentType: raw.ContentType, DurationMS: &dur, WS: isWS,
	})
	return recordMap(rec, err)
}

func writeError(w *flowstore.Writer, flowID string, rmeta flowstore.RequestMeta, msg string) (map[string]any, error) {
	rec, err := w.WriteError(flowID, rmeta, nil, msg)
	return recordMap(rec, err)
}

func sendLoaded(req *loadedRequest, deadline time.Time, insecure, allowWSUpgrade bool, proxy *up.Upstream) (*RawResponse, *websocket.Conn, error) {
	if req.isH2 {
		raw, err := sendH2(req.meta.Host, req.meta.Port, req.meta.Scheme, req.parsed, deadline, insecure, proxy)
		return raw, nil, err
	}
	return sendH1(req, deadline, insecure, allowWSUpgrade, proxy)
}

func Send(w *flowstore.Writer, name string, opts SendOptions) (map[string]any, error) {
	proxy, err := up.Parse(opts.Upstream)
	if err != nil {
		return nil, err
	}
	req, err := loadRequest(w, name, opts.FixContentLength)
	if err != nil {
		return nil, err
	}
	pw, err := prewrite(w, req)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	raw, wsConn, sendErr := sendLoaded(req, start.Add(seconds(opts.Timeout)), opts.Insecure, opts.WS != nil, proxy)
	if sendErr != nil {
		return writeError(w, pw[0].flowID, req.rmeta, errnoRepr(sendErr))
	}
	rec, err := writeResponseWithWS(w, pw[0].flowID, req.rmeta, raw, start, wsConn != nil)
	if err != nil {
		if wsConn != nil {
			wsConn.CloseNow()
		}
		return nil, err
	}
	if wsConn != nil {
		opts.WS.AttachDirect(pw[0].flowID, directWSURL(req), wsConn)
	}
	return rec, nil
}

// See ADR-0019.
func SendMultiName(w *flowstore.Writer, names []string, opts SendOptions, pipelining bool) ([]any, error) {
	proxy, err := up.Parse(opts.Upstream)
	if err != nil {
		return nil, err
	}
	if opts.FixContentLength {
		return nil, errs.Param("%s", "fix_content_length mutates request bytes and would overwrite the intentionally-wrong Content-Length that smuggling payloads depend on; send each request separately with fix_content_length or omit it for multi-name send")
	}
	if len(names) < 2 {
		return nil, errs.Param("multi-name send requires at least two names")
	}
	var loaded []*loadedRequest
	isH2All, isH1All := true, true
	for _, name := range names {
		req, err := loadRequest(w, name, false)
		if err != nil {
			return nil, err
		}
		if req.isH2 {
			isH1All = false
		} else {
			isH2All = false
		}
		if !strings.HasPrefix(strings.ToUpper(req.parsed.Version), "HTTP/2") && isBareBody(req.parsed) {
			return nil, errs.Param("%s", "request has a body with no Content-Length and no Transfer-Encoding, which requires half-closing the socket and is incompatible with multi-name send")
		}
		loaded = append(loaded, req)
	}
	if !isH2All && !isH1All {
		return nil, errs.Param("%s", "multi-name send cannot mix HTTP/1.1 and HTTP/2 request lines; use all HTTP/2 to send them as concurrent streams, or all HTTP/1.1 to send them in sequence on one connection")
	}
	if isH2All && pipelining {
		return nil, errs.Param("%s", "pipelining is HTTP/1.1 multi-name only (send-all-then-read-all sequential); HTTP/2 multi-name already sends as concurrent streams — drop pipelining for H2")
	}
	pw, err := prewrite(w, loaded...)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	deadline := start.Add(seconds(opts.Timeout))
	first := loaded[0]
	if isH2All {
		parsed := make([]*ParsedRequest, len(loaded))
		for i, r := range loaded {
			parsed[i] = r.parsed
		}
		raws, cerr := sendH2Concurrent(first.meta.Host, first.meta.Port, first.meta.Scheme, parsed, deadline, opts.Insecure, proxy)
		if cerr != nil {
			var cce *concurrentConnError
			if !errors.As(cerr, &cce) {
				return writeStepError(w, pw, 0, nil, errnoRepr(cerr), start)
			}
		}
		return writeConcurrentResults(w, pw, raws, start)
	}
	items := make([]pipelineItem, len(loaded))
	for i, r := range loaded {
		items[i] = pipelineItem{bytes: r.bytes, parsed: r.parsed}
	}
	raws, perr := sendH1Pipeline(first.meta.Host, first.meta.Port, first.meta.Scheme, items, deadline, opts.Insecure, pipelining, proxy)
	if perr != nil {
		var pe *pipelineError
		if errors.As(perr, &pe) {
			return writeStepError(w, pw, pe.failedStep, pe.partial, pe.Error(), start)
		}
		return writeStepError(w, pw, 0, nil, errnoRepr(perr), start)
	}
	out := make([]any, len(raws))
	for i, raw := range raws {
		rec, err := writeResponse(w, pw[i].flowID, pw[i].rmeta, raw, start)
		if err != nil {
			return nil, err
		}
		out[i] = rec
	}
	return out, nil
}

func writeStepError(w *flowstore.Writer, pw []prewritten, failedStep int, partial []*RawResponse, msg string, start time.Time) ([]any, error) {
	out := make([]any, 0, len(pw))
	for i, raw := range partial {
		rec, err := writeResponse(w, pw[i].flowID, pw[i].rmeta, raw, start)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	rec, err := writeError(w, pw[failedStep].flowID, pw[failedStep].rmeta, msg)
	if err != nil {
		return nil, err
	}
	out = append(out, rec)
	abortMsg := fmt.Sprintf("aborted: step %d failed (%s)", failedStep+1, msg)
	for _, p := range pw[failedStep+1:] {
		rec, err := writeError(w, p.flowID, p.rmeta, abortMsg)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// See ADR-0020.
func writeConcurrentResults(w *flowstore.Writer, pw []prewritten, results []concurrentResult, start time.Time) ([]any, error) {
	out := make([]any, len(results))
	for i, r := range results {
		var rec map[string]any
		var err error
		if se, ok := r.(*StreamError); ok {
			rec, err = writeError(w, pw[i].flowID, pw[i].rmeta, se.Msg)
		} else {
			rec, err = writeResponse(w, pw[i].flowID, pw[i].rmeta, r.(*RawResponse), start)
		}
		if err != nil {
			return nil, err
		}
		out[i] = rec
	}
	return out, nil
}

// See ADR-0020.
func SendRepeat(w *flowstore.Writer, name string, repeat int, opts SendOptions) ([]any, error) {
	proxy, err := up.Parse(opts.Upstream)
	if err != nil {
		return nil, err
	}
	if repeat < 2 {
		return nil, errs.Param("repeat must be >= 2 (got %d); for a single request use `request_send` with one name and no repeat", repeat)
	}
	req, err := loadRequest(w, name, opts.FixContentLength)
	if err != nil {
		return nil, err
	}
	copies := make([]*loadedRequest, repeat)
	for i := range copies {
		copies[i] = req
	}
	pw, err := prewrite(w, copies...)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	deadline := start.Add(seconds(opts.Timeout))
	var results []concurrentResult
	var cerr error
	if req.isH2 {
		parsed := make([]*ParsedRequest, repeat)
		for i := range parsed {
			parsed[i] = req.parsed
		}
		results, cerr = sendH2Concurrent(req.meta.Host, req.meta.Port, req.meta.Scheme, parsed, deadline, opts.Insecure, proxy)
		if cerr != nil {
			var cce *concurrentConnError
			if !errors.As(cerr, &cce) {
				return allErrors(w, pw, errnoRepr(cerr))
			}
		}
	} else {
		items := make([]pipelineItem, repeat)
		for i := range items {
			items[i] = pipelineItem{bytes: req.bytes, parsed: req.parsed}
		}
		results = sendH1Parallel(req.meta.Host, req.meta.Port, req.meta.Scheme, items, deadline, opts.Insecure, proxy)
	}
	return writeConcurrentResults(w, pw, results, start)
}

func allErrors(w *flowstore.Writer, pw []prewritten, msg string) ([]any, error) {
	out := make([]any, len(pw))
	for i, p := range pw {
		rec, err := writeError(w, p.flowID, p.rmeta, msg)
		if err != nil {
			return nil, err
		}
		out[i] = rec
	}
	return out, nil
}
