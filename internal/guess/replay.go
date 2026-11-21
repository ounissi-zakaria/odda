// See ADR-0001.
package guess

import (
	"bytes"
	"context"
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

const maxBodyRead = 16 << 20

type Target struct {
	Scheme  string
	Host    string
	Port    int
	Method  string
	Path    string
	Headers [][2]string
	Body    []byte
	IsH2    bool
}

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

type SenderOptions struct {
	IsH2     bool
	Insecure bool
	ProxyURL string
	Timeout  time.Duration
}

type Sender struct {
	client *http.Client
}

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
		// See ADR-0006.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

type Response struct {
	Status      int
	Body        []byte
	Header      http.Header
	BusterName  string
	BusterValue string
}

func (s *Sender) Send(ctx context.Context, t Target, mutate func(*http.Request)) (Response, error) {
	req, err := http.NewRequestWithContext(ctx, t.Method, t.BaseURL(), bytes.NewReader(t.Body))
	if err != nil {
		return Response{}, err
	}
	for _, h := range t.Headers {
		req.Header.Set(h[0], h[1])
	}
	req.Header.Del("Accept-Encoding")
	name := "fas_" + randHex()
	value := randHex()
	if req.URL.RawQuery != "" {
		req.URL.RawQuery += "&"
	}
	req.URL.RawQuery += name + "=" + value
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
	return Response{Status: resp.StatusCode, Body: body, Header: resp.Header, BusterName: name, BusterValue: value}, nil
}

func randHex() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
