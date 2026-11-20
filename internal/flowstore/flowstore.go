// Package flowstore gives fas read-only access to odda's .odda/ data dir:
// the flows.jsonl index and the per-flow directories odda writes.
// fas reads Flows; it never writes them.
package flowstore

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Record is one line of flows/flows.jsonl, odda's schema unchanged.
type Record struct {
	ID              string   `json:"id"`
	Method          string   `json:"method"`
	Scheme          string   `json:"scheme"`
	Host            string   `json:"host"`
	Port            int      `json:"port"`
	Path            string   `json:"path"`
	BrowserID       *string  `json:"browser_id"`
	StatusCode      int      `json:"status_code"`
	TotalDurationMS *float64 `json:"total_duration_ms"`
	BodyFile        string   `json:"body_file"`
	BodySHA256      string   `json:"body_sha256"`
	Error           *string  `json:"error"`
	WS              bool     `json:"ws"`
}

// HasError reports whether odda recorded a network error for this Flow
// instead of a response.
func (r Record) HasError() bool { return r.Error != nil }

// Flow is a Record plus the stored artifacts read from its flow dir.
type Flow struct {
	Record
	Request         []byte
	ResponseHeaders []byte // raw stored response headers, status line included
	ContentType     string // bare media type, e.g. "text/html"
	Body            []byte
}

// Reader reads one odda data dir.
type Reader struct {
	dataDir string
}

// NewReader returns a Reader over the given odda data dir (the dir
// containing flows/, objects/, …).
func NewReader(dataDir string) *Reader {
	return &Reader{dataDir: dataDir}
}

// ProjectDataDir mirrors odda's own resolution: .odda under the process
// working directory.
func ProjectDataDir() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ".odda"
	}
	return filepath.Join(cwd, ".odda")
}

// IndexPath is the flows.jsonl location for this data dir.
func (r *Reader) IndexPath() string {
	return filepath.Join(r.dataDir, "flows", "flows.jsonl")
}

// Records parses every index line.
func (r *Reader) Records() ([]Record, error) {
	data, err := os.ReadFile(r.IndexPath())
	if err != nil {
		return nil, err
	}
	var recs []Record
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("flows.jsonl: bad line %q: %w", line, err)
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

// ReadFlow loads the stored artifacts of one Record: the raw request
// bytes, the bare response content type, and the response body when one
// was stored. Missing optional artifacts are not errors; a missing flow
// dir is.
func (r *Reader) ReadFlow(rec Record) (Flow, error) {
	flowDir := filepath.Join(r.dataDir, "flows", rec.ID)
	request, err := os.ReadFile(filepath.Join(flowDir, "request"))
	if err != nil {
		return Flow{}, fmt.Errorf("flow %s: %w", rec.ID, err)
	}
	flow := Flow{Record: rec, Request: request}
	if headers, err := os.ReadFile(filepath.Join(flowDir, "response_headers")); err == nil {
		flow.ResponseHeaders = headers
		flow.ContentType = contentTypeFrom(headers)
	}
	if rec.BodyFile != "" {
		if body, err := os.ReadFile(filepath.Join(r.dataDir, rec.BodyFile)); err == nil {
			flow.Body = body
		}
	}
	return flow, nil
}

// ParsedRequest is the wire form of a stored request: the request line,
// the headers in captured order, and the body.
type ParsedRequest struct {
	Method  string
	Target  string // request target as on the wire, e.g. /app?id=5
	Headers [][2]string
	Body    []byte
}

// Header returns the first value of a header name, case-insensitive.
func (p ParsedRequest) Header(name string) string {
	for _, h := range p.Headers {
		if strings.EqualFold(h[0], name) {
			return h[1]
		}
	}
	return ""
}

// ParseRequest splits raw request bytes. Malformed lines are skipped,
// never fatal: extraction must survive whatever odda captured.
func ParseRequest(raw []byte) ParsedRequest {
	text := string(raw)
	var pr ParsedRequest
	reqLine, rest, _ := strings.Cut(text, "\r\n")
	method, targetRest, _ := strings.Cut(reqLine, " ")
	pr.Method = method
	pr.Target, _, _ = strings.Cut(targetRest, " ")
	headerBlock, body, _ := strings.Cut(rest, "\r\n\r\n")
	for _, h := range strings.Split(headerBlock, "\r\n") {
		if h == "" {
			continue
		}
		name, value, ok := strings.Cut(h, ":")
		if !ok {
			continue
		}
		pr.Headers = append(pr.Headers, [2]string{strings.TrimSpace(name), strings.TrimSpace(value)})
	}
	pr.Body = []byte(body)
	return pr
}

func contentTypeFrom(headerBytes []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(headerBytes))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), "Content-Type") {
			continue
		}
		media := strings.TrimSpace(value)
		if i := strings.IndexByte(media, ';'); i >= 0 {
			media = strings.TrimSpace(media[:i])
		}
		return strings.ToLower(media)
	}
	return ""
}
