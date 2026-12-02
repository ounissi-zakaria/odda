package flowstore

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ounissi-zakaria/odda/internal/httpx"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

// See ADR-0031, ADR-0034, ADR-0041, ADR-0045.

var mimeToExt = map[string]string{
	"application/json": ".json", "application/javascript": ".js", "text/javascript": ".js",
	"application/x-javascript": ".js", "text/html": ".html", "application/xhtml+xml": ".xhtml",
	"text/css": ".css", "text/xml": ".xml", "application/xml": ".xml", "application/atom+xml": ".xml",
	"application/rss+xml": ".xml", "text/plain": ".txt", "text/csv": ".csv",
	"text/tab-separated-values": ".tsv", "application/x-yaml": ".yaml", "text/yaml": ".yaml",
	"application/yaml": ".yaml", "image/svg+xml": ".svg", "image/jpeg": ".jpeg", "image/jpg": ".jpeg",
	"image/png": ".png", "image/gif": ".gif", "image/webp": ".webp", "image/x-icon": ".ico",
	"image/vnd.microsoft.icon": ".ico", "image/apng": ".apng", "image/avif": ".avif", "image/bmp": ".bmp",
	"image/tiff": ".tiff", "video/mp4": ".mp4", "video/webm": ".webm", "video/ogg": ".ogv",
	"video/x-msvideo": ".avi", "video/quicktime": ".mov", "audio/mpeg": ".mp3", "audio/ogg": ".ogg",
	"audio/wav": ".wav", "audio/webm": ".weba", "audio/aac": ".aac", "audio/flac": ".flac",
	"audio/x-midi": ".mid", "application/pdf": ".pdf", "application/zip": ".zip",
	"application/gzip": ".gz", "application/x-gzip": ".gz", "application/x-tar": ".tar",
	"application/octet-stream": ".bin", "application/x-protobuf": ".pb", "application/grpc": ".grpc",
	"application/grpc+proto": ".grpc", "application/grpc+json": ".grpc",
	"application/x-www-form-urlencoded": ".txt", "multipart/form-data": ".txt",
	"application/msgpack": ".msgpack", "application/x-msgpack": ".msgpack", "application/bson": ".bson",
	"application/wasm": ".wasm", "application/x-font-ttf": ".ttf", "application/x-font-otf": ".otf",
	"application/font-woff": ".woff", "application/font-woff2": ".woff2", "font/ttf": ".ttf",
	"font/otf": ".otf", "font/woff": ".woff", "font/woff2": ".woff2", "text/markdown": ".md",
	"text/calendar": ".ics", "text/vcard": ".vcf", "application/ld+json": ".jsonld",
	"application/schema+json": ".json", "application/manifest+json": ".json",
	"application/x-ndjson": ".ndjson", "application/vnd.api+json": ".json",
}

const (
	readOnlyMode = 0o444
	FlowsDirName = "flows"
	IndexName    = "flows.jsonl"
	ObjectsName  = "objects"
)

// MimeToExt maps a Content-Type to the extension of the stored body file.
func MimeToExt(contentType string) string {
	if contentType == "" {
		return ".bin"
	}
	mime := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if ext, ok := mimeToExt[mime]; ok {
		return ext
	}
	return ".bin"
}

// RequestMeta is the routing facts recorded beside every request file.
type RequestMeta struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Method string `json:"-"`
	Path   string `json:"-"`
}

// Record is one line of flows.jsonl.
type Record struct {
	ID            string   `json:"id"`
	Method        string   `json:"method"`
	Scheme        string   `json:"scheme"`
	Host          string   `json:"host"`
	Port          int      `json:"port"`
	Path          string   `json:"path"`
	BrowserID     *string  `json:"browser_id"`
	StatusCode    *int     `json:"status_code"`
	TotalDuration *float64 `json:"total_duration_ms"`
	BodyFile      *string  `json:"body_file"`
	BodySHA256    *string  `json:"body_sha256"`
	Error         *string  `json:"error"`
	WS            bool     `json:"ws"`
}

func (r Record) HasError() bool { return r.Error != nil && *r.Error != "" }

func (r Record) BodyPath(dataDir string) string {
	if r.BodyFile == nil {
		return ""
	}
	return filepath.Join(dataDir, filepath.FromSlash(*r.BodyFile))
}

// MarshalLine renders the record in the index's field order. An error record
// carries no body_sha256; ws appears only when true.
func (r Record) MarshalLine() ([]byte, error) {
	obj := pyjson.Obj{
		{Key: "id", Value: r.ID}, {Key: "method", Value: r.Method}, {Key: "scheme", Value: r.Scheme},
		{Key: "host", Value: r.Host}, {Key: "port", Value: r.Port}, {Key: "path", Value: r.Path},
		{Key: "browser_id", Value: strValue(r.BrowserID)}, {Key: "status_code", Value: intValue(r.StatusCode)},
		{Key: "total_duration_ms", Value: floatValue(r.TotalDuration)}, {Key: "body_file", Value: strValue(r.BodyFile)},
	}
	if !r.HasError() {
		obj = append(obj, pyjson.Pair{Key: "body_sha256", Value: strValue(r.BodySHA256)})
	}
	obj = append(obj, pyjson.Pair{Key: "error", Value: strValue(r.Error)})
	if r.WS {
		obj = append(obj, pyjson.Pair{Key: "ws", Value: true})
	}
	return pyjson.MarshalLine(obj)
}

func strValue(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func intValue(i *int) any {
	if i == nil {
		return nil
	}
	return *i
}

func floatValue(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

// Writer appends Flows to the Data dir. Every exported method is safe for
// concurrent use.
type Writer struct {
	DataDir  string
	flowsDir string
	index    string
	next     atomic.Int64
	mu       sync.Mutex
	observer func(Record, *Captured)
	reqs     *requestBuffer
}

// NewWriter returns a writer over dataDir, numbering flows after the highest
// id already on disk.
func NewWriter(dataDir string) *Writer {
	return &Writer{
		DataDir:  dataDir,
		flowsDir: filepath.Join(dataDir, FlowsDirName),
		index:    filepath.Join(dataDir, FlowsDirName, IndexName),
		next:     atomic.Int64{},
		reqs:     newRequestBuffer(),
	}
}

// Init scans the flows dir so new ids continue after the highest stored one.
// It is called once by the session boot, after the data dir is known.
func (w *Writer) Init() {
	w.next.Store(scanMaxFlowID(w.flowsDir) + 1)
}

func scanMaxFlowID(flowsDir string) int64 {
	entries, err := os.ReadDir(flowsDir)
	if err != nil {
		return 0
	}
	var max int64
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if n, err := strconv.ParseInt(e.Name(), 10, 64); err == nil && n > max {
			max = n
		}
	}
	return max
}

// FlowsDir is the directory holding flow records and the index.
func (w *Writer) FlowsDir() string { return w.flowsDir }

func (w *Writer) ensureFlowsDir() error { return os.MkdirAll(w.flowsDir, 0o755) }

// AllocFlowID reserves the next flow directory.
func (w *Writer) AllocFlowID() (string, error) {
	if err := w.ensureFlowsDir(); err != nil {
		return "", err
	}
	for {
		id := fmt.Sprintf("%05d", w.next.Add(1)-1)
		if err := os.Mkdir(filepath.Join(w.flowsDir, id), 0o755); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return "", err
		}
		return id, nil
	}
}

func writeReadOnly(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	return os.Chmod(path, readOnlyMode)
}

// WriteRequest stores a request's bytes (origin-form, as captured).
func (w *Writer) WriteRequest(flowID string, request []byte) error {
	w.reqs.keep(flowID, request)
	return writeReadOnly(filepath.Join(w.flowsDir, flowID, "request"), request)
}

// WriteMeta stores the routing facts beside a request.
func (w *Writer) WriteMeta(flowID string, meta RequestMeta) error {
	line, err := pyjson.Marshal(pyjson.Obj{{Key: "scheme", Value: meta.Scheme}, {Key: "host", Value: meta.Host}, {Key: "port", Value: meta.Port}})
	if err != nil {
		return err
	}
	return writeReadOnly(filepath.Join(w.flowsDir, flowID, "meta.json"), line)
}

// ResponseInput carries what WriteResponse needs beyond the request's meta.
type ResponseInput struct {
	FlowID      string
	Meta        RequestMeta
	StatusCode  int
	Head        []byte
	Body        []byte
	HasBody     bool
	ContentType string
	DurationMS  *float64
	BrowserID   *string
	WS          bool
}

// WriteResponse stores the response, dedupes the body into the objects pool,
// and appends the index record.
func (w *Writer) WriteResponse(in ResponseInput) (Record, error) {
	flowDir := filepath.Join(w.flowsDir, in.FlowID)
	code := in.StatusCode
	rec := Record{ID: in.FlowID, Method: in.Meta.Method, Scheme: in.Meta.Scheme, Host: in.Meta.Host, Port: in.Meta.Port, Path: in.Meta.Path, BrowserID: in.BrowserID, StatusCode: &code, TotalDuration: in.DurationMS, WS: in.WS}
	if in.HasBody {
		bodyName := "response_body" + MimeToExt(in.ContentType)
		digest, err := w.writeObject(in.FlowID, in.Body)
		if err != nil {
			return rec, err
		}
		if err := os.Link(w.objectPath(digest), filepath.Join(flowDir, bodyName)); err != nil {
			if err := writeReadOnly(filepath.Join(flowDir, bodyName), in.Body); err != nil {
				return rec, err
			}
		}
		bodyFile := FlowsDirName + "/" + in.FlowID + "/" + bodyName
		rec.BodyFile = &bodyFile
		rec.BodySHA256 = &digest
	}
	if err := writeReadOnly(filepath.Join(flowDir, "response_headers"), in.Head); err != nil {
		return rec, err
	}
	cap := &Captured{Head: in.Head}
	if in.HasBody {
		cap.Body = in.Body
	}
	return rec, w.appendRecord(rec, cap)
}

func (w *Writer) objectPath(digest string) string {
	return filepath.Join(w.DataDir, ObjectsName, digest)
}

func (w *Writer) writeObject(flowID string, body []byte) (string, error) {
	sum := sha256.Sum256(body)
	digest := fmt.Sprintf("%x", sum)
	obj := w.objectPath(digest)
	if _, err := os.Stat(obj); err == nil {
		return digest, nil
	}
	objDir := filepath.Dir(obj)
	if err := os.MkdirAll(objDir, 0o755); err != nil {
		return "", err
	}
	tmp := filepath.Join(objDir, digest+"-"+flowID+".part")
	if err := writeReadOnly(tmp, body); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, obj); err != nil {
		return "", err
	}
	return digest, nil
}

// WriteError stores an error Flow: request recorded, no response.
func (w *Writer) WriteError(flowID string, meta RequestMeta, browserID *string, msg string) (Record, error) {
	if err := writeReadOnly(filepath.Join(w.flowsDir, flowID, "error"), []byte(msg)); err != nil {
		return Record{}, err
	}
	rec := Record{ID: flowID, Method: meta.Method, Scheme: meta.Scheme, Host: meta.Host, Port: meta.Port, Path: meta.Path, BrowserID: browserID, Error: &msg}
	return rec, w.appendRecord(rec, &Captured{})
}

func (w *Writer) appendRecord(rec Record, cap *Captured) error {
	line, err := rec.MarshalLine()
	if err != nil {
		return err
	}
	w.mu.Lock()
	f, err := os.OpenFile(w.index, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		w.mu.Unlock()
		return err
	}
	_, werr := f.Write(line)
	cerr := f.Close()
	obs := w.observer
	cap.Request = w.reqs.take(rec.ID)
	w.mu.Unlock()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	if obs != nil {
		observe(obs, rec, cap)
	}
	return nil
}

func observe(obs func(Record, *Captured), rec Record, cap *Captured) {
	defer func() { _ = recover() }()
	obs(rec, cap)
}

func (w *Writer) SetObserver(obs func(Record, *Captured)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.observer = obs
}

// WriteWSMessage appends one message line to a Flow's WebSocket sidecar.
func (w *Writer) WriteWSMessage(flowID, direction, opcode, content string, ts float64) error {
	return w.appendSidecar(flowID, pyjson.Obj{{Key: "from", Value: direction}, {Key: "opcode", Value: opcode}, {Key: "content", Value: content}, {Key: "ts", Value: ts}})
}

// WriteWSClose appends the terminal close record and seals the sidecar.
func (w *Writer) WriteWSClose(flowID string, code *int, reason *string, closedByClient bool) error {
	err := w.appendSidecar(flowID, pyjson.Obj{{Key: "type", Value: "close"}, {Key: "code", Value: intValue(code)}, {Key: "reason", Value: strValue(reason)}, {Key: "closed_by_client", Value: closedByClient}})
	if err != nil {
		return err
	}
	return os.Chmod(filepath.Join(w.flowsDir, flowID, "ws.jsonl"), readOnlyMode)
}

func (w *Writer) appendSidecar(flowID string, obj pyjson.Obj) error {
	line, err := pyjson.MarshalLine(obj)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(w.flowsDir, flowID, "ws.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(line)
	return err
}

// Latin1Decode maps every byte to the code point of the same value, the
// bijective escape the WebSocket sidecar uses for binary frames.
func Latin1Decode(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

// UTF8Replace decodes text leniently, like Python's errors="replace".
func UTF8Replace(b []byte) string { return strings.ToValidUTF8(string(b), "\uFFFD") }

// Now is the clock the sidecar timestamps read, replaceable in tests.
var Now = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// ReadRecords parses every index line in order.
func ReadRecords(dataDir string) ([]Record, error) {
	f, err := os.Open(filepath.Join(dataDir, FlowsDirName, IndexName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 64<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, sc.Err()
}

// Flow is one stored Flow read back from disk.
type Flow struct {
	Record
	Meta         RequestMeta
	Request      []byte
	ResponseHead []byte
	Body         []byte
}

// ReadFlow loads a Flow's record, request bytes, meta, response head, and body.
func ReadFlow(dataDir, id string) (*Flow, error) {
	dir := filepath.Join(dataDir, FlowsDirName, id)
	fl := &Flow{}
	req, err := os.ReadFile(filepath.Join(dir, "request"))
	if err != nil {
		return nil, err
	}
	fl.Request = req
	if metaBytes, err := os.ReadFile(filepath.Join(dir, "meta.json")); err == nil {
		_ = json.Unmarshal(metaBytes, &fl.Meta)
	}
	if head, err := os.ReadFile(filepath.Join(dir, "response_headers")); err == nil {
		fl.ResponseHead = head
	}
	recs, err := ReadRecords(dataDir)
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		if r.ID == id {
			fl.Record = r
		}
	}
	if fl.BodyFile != nil {
		if body, err := os.ReadFile(filepath.Join(dataDir, filepath.FromSlash(*fl.BodyFile))); err == nil {
			fl.Body = body
		}
	}
	if parsed, err := httpx.ParseRequestHead(SplitHead(req)); err == nil {
		fl.Meta.Method = parsed.Method
		fl.Meta.Path = parsed.Path()
	}
	return fl, nil
}

// SplitHead returns the head of a stored request: everything through the
// blank line.
func SplitHead(b []byte) []byte {
	if i := bytes.Index(b, []byte("\r\n\r\n")); i >= 0 {
		return b[:i+4]
	}
	if i := bytes.Index(b, []byte("\n\n")); i >= 0 {
		return b[:i+2]
	}
	return b
}

// ValidFlowID reports whether id has the five-digit flow id shape.
func ValidFlowID(id string) bool {
	if len(id) != 5 {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
