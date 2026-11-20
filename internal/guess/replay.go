// Package guess is fas's active half: it replays a captured Flow in its
// captured protocol, packing Candidate names into buckets, binary-
// searching differing responses down to single names, and confirming
// each discovery with a solo send. Sends dial direct (ADR-0001).
package guess

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"odda-fas/internal/flowstore"
)

// maxBodyRead caps how much of a response is read for diffing.
const maxBodyRead = 16 << 20

// Target is one captured request ready for replay: the odda Record's
// scheme/host/port plus the parsed request wire form, minus hop-level
// headers.
type Target struct {
	Scheme  string
	Host    string
	Port    int
	Method  string
	Path    string // request target as captured, query included
	Headers [][2]string
	Body    []byte
	IsH2    bool
}

// ParseTarget builds a replayable Target from a Flow's stored artifacts.
// Protocol comes from the response status line odda writes: "HTTP/1.x"
// replays as h1, "HTTP/2.0" replays as h2 — same-protocol, no
// down-conversion.
func ParseTarget(rec flowstore.Record, request, responseHeaders []byte) Target {
	pr := flowstore.ParseRequest(request)
	t := Target{
		Scheme: rec.Scheme,
		Host:   rec.Host,
		Port:   rec.Port,
		Method: pr.Method,
		Path:   pr.Target,
		Body:   pr.Body,
		IsH2:   isH2(responseHeaders),
	}
	for _, h := range pr.Headers {
		if strings.EqualFold(h[0], "Host") || strings.EqualFold(h[0], "Content-Length") {
			continue
		}
		t.Headers = append(t.Headers, h)
	}
	return t
}

// BaseURL is the absolute URL a replay is sent to.
func (t Target) BaseURL() string {
	hostPort := t.Host
	defaulted := (t.Scheme == "https" && t.Port == 443) || (t.Scheme == "http" && t.Port == 80)
	if !defaulted && t.Port != 0 {
		hostPort = net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	}
	return t.Scheme + "://" + hostPort + t.Path
}

func isH2(responseHeaders []byte) bool {
	first, _, _ := strings.Cut(string(responseHeaders), "\r\n")
	return first != "" && !strings.HasPrefix(first, "HTTP/1.")
}

// NewTransport builds the outbound transport for a replay: h1 or h2 as
// captured, TLS verify default with insecure opt-in, optional outbound
// proxy, compression disabled so response bytes stay comparable.
func NewTransport(isH2, insecure bool, proxyURL string) *http.Transport {
	tlsCfg := &tls.Config{InsecureSkipVerify: insecure} //nolint:gosec — explicit opt-in
	if isH2 {
		tlsCfg.NextProtos = []string{"h2"}
	} else {
		tlsCfg.NextProtos = []string{"http/1.1"}
	}
	tr := &http.Transport{
		TLSClientConfig:    tlsCfg,
		ForceAttemptHTTP2:  isH2,
		DisableCompression: true,
	}
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return tr
}

// SenderOptions configures one guess run's outbound client.
type SenderOptions struct {
	IsH2     bool
	Insecure bool
	ProxyURL string
	Timeout  time.Duration
}

// Sender replays Targets through one shared client.
type Sender struct {
	client *http.Client
}

// NewSender builds a Sender; a malformed proxy URL is an error, an
// unreachable proxy is the run's problem at send time.
func NewSender(o SenderOptions) (*Sender, error) {
	if o.ProxyURL != "" {
		if _, err := url.Parse(o.ProxyURL); err != nil {
			return nil, fmt.Errorf("bad proxy URL: %w", err)
		}
	}
	if o.Timeout <= 0 {
		o.Timeout = 15 * time.Second
	}
	return &Sender{client: &http.Client{
		Transport: NewTransport(o.IsH2, o.Insecure, o.ProxyURL),
		Timeout:   o.Timeout,
	}}, nil
}

// Response is what a replay returns: enough to fingerprint and diff.
type Response struct {
	Status int
	Body   []byte
	Header http.Header
}

// Send replays a Target with a fresh dynamic cache-buster param
// (fas_cb=<rand>) on every request, then applies mutate (the bucket or
// solo injection) before sending.
func (s *Sender) Send(t Target, mutate func(*http.Request)) (Response, error) {
	req, err := http.NewRequest(t.Method, t.BaseURL(), bytes.NewReader(t.Body))
	if err != nil {
		return Response{}, err
	}
	for _, h := range t.Headers {
		req.Header.Set(h[0], h[1])
	}
	q := req.URL.Query()
	q.Set("fas_"+randHex(), randHex())
	req.URL.RawQuery = q.Encode()
	if mutate != nil {
		mutate(req)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyRead))
	if err != nil {
		return Response{}, err
	}
	return Response{Status: resp.StatusCode, Body: body, Header: resp.Header}, nil
}

func randHex() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
