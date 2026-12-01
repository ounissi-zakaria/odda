package testfix

import (
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/http2"
)

const (
	wsHelloText    = "s2c-hello"
	defaultRaceDir = "/tmp/odda-race"
)

var (
	wsHelloBytes = []byte("\x83\xa4kind\x00\x01\xfe\xffs2c-binary\xff")
	processStart = time.Now()
)

type dynHandler struct {
	raceDir string
}

func DynServer(t *testing.T) *Server {
	t.Helper()
	return dynServer(t, defaultRaceDir, true)
}

func DynServerWithRaceDir(t *testing.T, raceDir string) *Server {
	t.Helper()
	return dynServer(t, raceDir, true)
}

func WSEchoPlain(t *testing.T) *Server {
	t.Helper()
	return dynServer(t, defaultRaceDir, false)
}

func dynServer(t *testing.T, raceDir string, tlsMode bool) *Server {
	t.Helper()
	srv := &http.Server{Handler: &dynHandler{raceDir: raceDir}}
	if tlsMode {
		srv.TLSConfig = &tls.Config{
			Certificates: []tls.Certificate{sharedCert().cert},
			NextProtos:   []string{"h2", "http/1.1"},
		}
		http2.ConfigureServer(srv, &http2.Server{})
	}
	return serveHTTP(t, srv, tlsMode)
}

func (d *dynHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if isWebSocketUpgrade(r) {
		serveWSEcho(w, r)
		return
	}
	q, _ := url.ParseQuery(r.URL.RawQuery)
	if race := q.Get("race"); race != "" {
		recordRace(d.raceDir, race)
	}
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return
	}
	body := []byte(q.Get("body"))
	status := http.StatusOK
	if s, ok := q["status"]; ok {
		n, err := strconv.Atoi(s[0])
		if err != nil {
			http.Error(w, "", http.StatusInternalServerError)
			return
		}
		status = n
	}
	var fields [][2]string
	hasContentType := false
	for _, h := range q["header"] {
		name, value, ok := strings.Cut(h, ":")
		if !ok {
			continue
		}
		name = strings.ToLower(strings.TrimSpace(name))
		hasContentType = hasContentType || name == "content-type"
		fields = append(fields, [2]string{name, strings.TrimSpace(value)})
	}
	if !hasContentType {
		fields = append(fields, [2]string{"content-type", "text/plain; charset=utf-8"})
	}
	if _, ok := q["gzip"]; ok {
		body = gzipBody(body)
		fields = append(fields, [2]string{"content-encoding", "gzip"})
	}
	fields = append(fields, [2]string{"content-length", strconv.Itoa(len(body))})
	h := w.Header()
	for _, f := range fields {
		h.Add(f[0], f[1])
	}
	w.WriteHeader(status)
	w.Write(body)
}

func gzipBody(body []byte) []byte {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		panic(err)
	}
	zw.Write(body)
	zw.Close()
	return buf.Bytes()
}

func isWebSocketUpgrade(r *http.Request) bool {
	return httpguts.HeaderValuesContainsToken(r.Header.Values("Connection"), "Upgrade") &&
		httpguts.HeaderValuesContainsToken(r.Header.Values("Upgrade"), "websocket")
}

func recordRace(dir, id string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, id), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%d\n", time.Since(processStart).Nanoseconds())
}

func serveWSEcho(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		CompressionMode:    websocket.CompressionContextTakeover,
	})
	if err != nil {
		return
	}
	defer c.Close(websocket.StatusInternalError, "")
	ctx := r.Context()
	if c.Write(ctx, websocket.MessageText, []byte(wsHelloText)) != nil {
		return
	}
	if c.Write(ctx, websocket.MessageBinary, wsHelloBytes) != nil {
		return
	}
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		if c.Write(ctx, typ, data) != nil {
			return
		}
	}
}
