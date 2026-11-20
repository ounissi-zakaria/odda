// See GLOSSARY.md.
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

func (r Record) HasError() bool { return r.Error != nil }

type Flow struct {
	Record
	Request         []byte
	ResponseHeaders []byte
	ContentType     string
	Body            []byte
}

type Reader struct {
	dataDir string
}

func NewReader(dataDir string) *Reader {
	return &Reader{dataDir: dataDir}
}

func ProjectDataDir() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ".odda"
	}
	return filepath.Join(cwd, ".odda")
}

func (r *Reader) IndexPath() string {
	return filepath.Join(r.dataDir, "flows", "flows.jsonl")
}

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

type ParsedRequest struct {
	Method  string
	Target  string
	Headers [][2]string
	Body    []byte
}

func (p ParsedRequest) Header(name string) string {
	for _, h := range p.Headers {
		if strings.EqualFold(h[0], name) {
			return h[1]
		}
	}
	return ""
}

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
