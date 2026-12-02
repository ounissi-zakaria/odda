package scanner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
)

// See ADR-0035, ADR-0043.
var ErrNotStored = errors.New("scanner: flow has no such stored material")

var datasetRecordFields = []string{"id", "method", "scheme", "host", "port", "path", "browser_id", "status_code", "error"}

var datasetScanReads = func() map[string]bool {
	m := map[string]bool{"body": true, "body_bytes": true, "content_type": true, "response_headers": true, "is_browser": true}
	for _, f := range datasetRecordFields {
		m["record."+f] = true
	}
	return m
}()

type Pair struct {
	Name  string
	Value string
}

type DatasetFacet struct {
	Method     string
	Scheme     string
	Host       string
	Port       int
	Path       string
	BrowserID  string
	HasBrowser bool
	StatusCode int
	HasStatus  bool
	Error      string
	HasError   bool
	Suffix     string
	Headers    string
	HasHeaders bool
}

type parsedRequest struct {
	method  string
	path    string
	query   []Pair
	headers []Pair
}

type FlowView struct {
	dataDir   string
	flowDir   string
	rec       flowstore.Record
	index     *flowIndex
	cap       flowstore.Captured
	reads     map[string]struct{}
	request   string
	parsed    *parsedRequest
	headers   string
	body      string
	bodyBytes []byte
	mime      string
	loaded    uint8
}

const (
	loadedRequest = 1 << iota
	loadedParsed
	loadedHeaders
	loadedBody
	loadedBytes
	loadedMime
)

func NewFlowView(dataDir string, rec flowstore.Record) *FlowView {
	return &FlowView{dataDir: dataDir, flowDir: filepath.Join(dataDir, "flows", rec.ID), rec: rec}
}

func (v *FlowView) note(member string) {
	if v.reads != nil {
		v.reads[member] = struct{}{}
	}
}

func (v *FlowView) beginTrack() map[string]struct{} {
	prev := v.reads
	v.reads = map[string]struct{}{}
	return prev
}

func (v *FlowView) endTrack(prev map[string]struct{}) map[string]struct{} {
	reads := v.reads
	v.reads = prev
	return reads
}

func (v *FlowView) NoteRecord(key string) {
	v.note("record." + key)
}

func (v *FlowView) Record() flowstore.Record {
	v.note("record")
	return v.rec
}

func (v *FlowView) RawRecord() flowstore.Record { return v.rec }

func (v *FlowView) FindFlows(host, path string, status *int) []flowstore.Record {
	v.note("find_flows")
	if v.index == nil {
		return nil
	}
	return v.index.find(host, path, status)
}

func (v *FlowView) IsBrowser() bool {
	v.note("is_browser")
	return v.rec.BrowserID != nil
}

func (v *FlowView) Request() (string, error) {
	v.note("request")
	if v.loaded&loadedRequest == 0 {
		data := v.cap.Request
		if data == nil {
			var err error
			if data, err = os.ReadFile(filepath.Join(v.flowDir, "request")); err != nil {
				return "", notStored(filepath.Join(v.flowDir, "request"), err)
			}
		}
		v.request, v.loaded = DecodeUTF8(data), v.loaded|loadedRequest
	}
	return v.request, nil
}

func (v *FlowView) RequestMethod() (string, error) {
	v.note("request_method")
	p, err := v.parseRequest()
	if err != nil {
		return "", err
	}
	return p.method, nil
}

func (v *FlowView) RequestPath() (string, error) {
	v.note("request_path")
	p, err := v.parseRequest()
	if err != nil {
		return "", err
	}
	return p.path, nil
}

func (v *FlowView) RequestQuery() ([]Pair, error) {
	v.note("request_query")
	p, err := v.parseRequest()
	if err != nil {
		return nil, err
	}
	return p.query, nil
}

func (v *FlowView) RequestHeaders() ([]Pair, error) {
	v.note("request_headers")
	p, err := v.parseRequest()
	if err != nil {
		return nil, err
	}
	return p.headers, nil
}

func (v *FlowView) parseRequest() (*parsedRequest, error) {
	if v.loaded&loadedParsed != 0 {
		return v.parsed, nil
	}
	req, err := v.Request()
	if err != nil {
		return nil, err
	}
	head, _, _ := strings.Cut(req, "\r\n\r\n")
	lines := strings.Split(head, "\r\n")
	parts := strings.Split(lines[0], " ")
	p := &parsedRequest{method: parts[0]}
	if len(parts) > 1 {
		p.path = parts[1]
	}
	for _, line := range lines[1:] {
		name, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		p.headers = append(p.headers, Pair{Name: name, Value: strings.TrimSpace(value)})
	}
	p.query = parseQSL(queryOf(p.path))
	v.parsed, v.loaded = p, v.loaded|loadedParsed
	return p, nil
}

func (v *FlowView) ResponseHeaders() (string, error) {
	v.note("response_headers")
	if v.loaded&loadedHeaders == 0 {
		data := v.cap.Head
		if data == nil {
			var err error
			if data, err = os.ReadFile(filepath.Join(v.flowDir, "response_headers")); err != nil {
				return "", notStored(filepath.Join(v.flowDir, "response_headers"), err)
			}
		}
		v.headers, v.loaded = DecodeUTF8(data), v.loaded|loadedHeaders
	}
	return v.headers, nil
}

func (v *FlowView) Body() (string, error) {
	v.note("body")
	if v.loaded&loadedBody == 0 {
		data, err := v.readBody()
		if err != nil {
			return "", err
		}
		v.body, v.loaded = DecodeUTF8(data), v.loaded|loadedBody
	}
	return v.body, nil
}

func (v *FlowView) BodyBytes() ([]byte, error) {
	v.note("body_bytes")
	if v.loaded&loadedBytes == 0 {
		data, err := v.readBody()
		if err != nil {
			return nil, err
		}
		v.bodyBytes, v.loaded = data, v.loaded|loadedBytes
	}
	return v.bodyBytes, nil
}

func (v *FlowView) readBody() ([]byte, error) {
	if v.cap.Body != nil {
		return v.cap.Body, nil
	}
	if v.rec.BodyFile == nil {
		return nil, &NotStoredError{}
	}
	data, err := os.ReadFile(filepath.Join(v.dataDir, filepath.FromSlash(*v.rec.BodyFile)))
	if err != nil {
		return nil, notStored(filepath.Join(v.dataDir, filepath.FromSlash(*v.rec.BodyFile)), err)
	}
	return data, nil
}

func (v *FlowView) ContentType() (string, error) {
	v.note("content_type")
	if v.loaded&loadedMime == 0 {
		stored := v.cap.Head != nil
		if !stored {
			_, err := os.Stat(filepath.Join(v.flowDir, "response_headers"))
			stored = err == nil
		}
		if stored {
			headers, err := v.ResponseHeaders()
			if err != nil {
				return "", err
			}
			for _, line := range strings.Split(headers, "\n") {
				if strings.HasPrefix(strings.ToLower(line), "content-type:") {
					v.mime = strings.TrimSpace(line[len("content-type:"):])
					break
				}
			}
		}
		v.loaded |= loadedMime
	}
	return v.mime, nil
}

func (v *FlowView) DatasetFacet() DatasetFacet {
	reads := v.reads
	v.reads = nil
	defer func() { v.reads = reads }()
	f := DatasetFacet{Method: v.rec.Method, Scheme: v.rec.Scheme, Host: v.rec.Host, Port: v.rec.Port, Path: v.rec.Path}
	if v.rec.BrowserID != nil {
		f.BrowserID, f.HasBrowser = *v.rec.BrowserID, true
	}
	if v.rec.StatusCode != nil {
		f.StatusCode, f.HasStatus = *v.rec.StatusCode, true
	}
	if v.rec.Error != nil {
		f.Error, f.HasError = *v.rec.Error, true
	}
	if v.rec.BodyFile != nil {
		f.Suffix = filepath.Ext(*v.rec.BodyFile)
	}
	if headers, err := v.ResponseHeaders(); err == nil {
		f.Headers, f.HasHeaders = headers, true
	}
	return f
}

func (v *FlowView) datasetPure(reads map[string]struct{}) bool {
	for member := range reads {
		if !datasetScanReads[member] {
			return false
		}
	}
	return true
}

type NotStoredError struct{ Path string }

func (e *NotStoredError) Error() string {
	if e.Path == "" {
		return ErrNotStored.Error()
	}
	return ErrNotStored.Error() + ": " + e.Path
}

func (e *NotStoredError) Is(target error) bool { return target == ErrNotStored }

func notStored(path string, err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return &NotStoredError{Path: path}
	}
	return err
}

func queryOf(path string) string {
	q := strings.IndexByte(path, '?')
	if q < 0 {
		return ""
	}
	if hash := strings.IndexByte(path[:q], '#'); hash >= 0 {
		return ""
	}
	rest := path[q+1:]
	if hash := strings.IndexByte(rest, '#'); hash >= 0 {
		return rest[:hash]
	}
	return rest
}

func parseQSL(qs string) []Pair {
	if qs == "" {
		return nil
	}
	var out []Pair
	for _, pair := range strings.Split(qs, "&") {
		if pair == "" {
			continue
		}
		name, value, found := strings.Cut(pair, "=")
		if !found || value == "" {
			continue
		}
		out = append(out, Pair{Name: unquotePlus(name), Value: unquotePlus(value)})
	}
	return out
}

func unquotePlus(s string) string {
	plus := strings.Contains(s, "+")
	pct := strings.Contains(s, "%")
	if !plus && !pct {
		return s
	}
	s = strings.ReplaceAll(s, "+", " ")
	if !pct {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) {
			hi, lo := hexDigit(s[i+1]), hexDigit(s[i+2])
			if hi >= 0 && lo >= 0 {
				out = append(out, byte(hi<<4|lo))
				i += 2
				continue
			}
		}
		out = append(out, c)
	}
	return DecodeUTF8(out)
}
