package testfix

import (
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestDynServerHTTP1QueryContract(t *testing.T) {
	dyn := DynServer(t)
	c := h1Client()
	base := dyn.TLSBase()

	resp, body := get(t, c, base+"/")
	if resp.Proto != "HTTP/1.1" || resp.StatusCode != 200 || body != "" {
		t.Errorf("defaults: proto=%s status=%d body=%q", resp.Proto, resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("default Content-Type = %q", ct)
	}
	if resp.ContentLength != 0 {
		t.Errorf("default Content-Length = %d", resp.ContentLength)
	}

	resp, body = get(t, c, base+"/a?body=hello+world&status=404")
	if resp.StatusCode != 404 || body != "hello world" || resp.ContentLength != 11 {
		t.Errorf("body/status: status=%d body=%q len=%d", resp.StatusCode, body, resp.ContentLength)
	}

	raw := rawTLS(t, dyn.Port, "GET /?body=hi&header=X-Foo:bar&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	if !strings.HasPrefix(raw, "HTTP/1.1 200 ") {
		t.Errorf("status line = %q", firstLine(raw))
	}
	for _, want := range []string{"\r\nX-Foo: bar\r\n", "\r\nContent-Type: application/json\r\n", "\r\nContent-Length: 2\r\n", "\r\n\r\nhi"} {
		if !strings.Contains(raw, want) {
			t.Errorf("raw response missing %q:\n%s", want, raw)
		}
	}
	if n := strings.Count(strings.ToLower(raw), "content-type:"); n != 1 {
		t.Errorf("content-type lines = %d, want exactly the header= override:\n%s", n, raw)
	}
	if n := strings.Count(strings.ToLower(raw), "content-length:"); n != 1 {
		t.Errorf("content-length lines = %d, want 1:\n%s", n, raw)
	}

	resp, body = get(t, c, base+"/?header=set-cookie:a%3D1%3B%20Path%3D/&header=set-cookie:b%3D2%3B%20Path%3D/")
	got := resp.Header.Values("Set-Cookie")
	if len(got) != 2 || got[0] != "a=1; Path=/" || got[1] != "b=2; Path=/" || body != "" {
		t.Errorf("set-cookie = %q, body = %q", got, body)
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/?body=gzip-decoded-ok&header=Content-Type:application/json&gzip=1", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	gresp, err := c.Do(req)
	if err != nil {
		t.Fatalf("gzip GET: %v", err)
	}
	zbody, _ := io.ReadAll(gresp.Body)
	gresp.Body.Close()
	if gresp.StatusCode != 200 || gresp.Header.Get("Content-Encoding") != "gzip" || gresp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("gzip headers: status=%d enc=%q type=%q", gresp.StatusCode, gresp.Header.Get("Content-Encoding"), gresp.Header.Get("Content-Type"))
	}
	zr, err := gzip.NewReader(strings.NewReader(string(zbody)))
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil || string(plain) != "gzip-decoded-ok" {
		t.Errorf("gunzipped = %q, err=%v", plain, err)
	}
	if gresp.ContentLength != int64(len(zbody)) {
		t.Errorf("gzip Content-Length = %d, want %d", gresp.ContentLength, len(zbody))
	}

	resp, body = get(t, c, base+"/?status=201&header=X-Mixed%3A%20%20spaced%20%20&header=nocolon")
	if resp.StatusCode != 201 || resp.Header.Get("X-Mixed") != "spaced" || resp.Header.Get("Nocolon") != "" {
		t.Errorf("header parsing: status=%d x-mixed=%q nocolon=%q", resp.StatusCode, resp.Header.Get("X-Mixed"), resp.Header.Get("Nocolon"))
	}

	req, _ = http.NewRequest(http.MethodPost, base+"/?body=posted", strings.NewReader("coupon=X20"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	presp, err := c.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	pbody, _ := io.ReadAll(presp.Body)
	presp.Body.Close()
	if presp.StatusCode != 200 || string(pbody) != "posted" {
		t.Errorf("POST: status=%d body=%q", presp.StatusCode, pbody)
	}

	req, _ = http.NewRequest(http.MethodHead, base+"/?body=abc", nil)
	hresp, err := c.Do(req)
	if err != nil {
		t.Fatalf("HEAD: %v", err)
	}
	hbody, _ := io.ReadAll(hresp.Body)
	hresp.Body.Close()
	if hresp.StatusCode != 200 || hresp.ContentLength != 3 || len(hbody) != 0 {
		t.Errorf("HEAD: status=%d len=%d body=%q", hresp.StatusCode, hresp.ContentLength, hbody)
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\r\n")
	return s
}

func TestDynServerRaceDir(t *testing.T) {
	raceDir := filepath.Join(t.TempDir(), "race")
	dyn := DynServerWithRaceDir(t, raceDir)
	c := h1Client()
	var wg sync.WaitGroup
	statuses := make(chan int, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.Get(dyn.TLSBase() + "/a?body=ok&status=200&header=Content-Type:application/json&race=h2")
			if err != nil {
				statuses <- 0
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			statuses <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(statuses)
	for s := range statuses {
		if s != 200 {
			t.Errorf("status = %d, want 200", s)
		}
	}
	data, err := os.ReadFile(filepath.Join(raceDir, "h2"))
	if err != nil {
		t.Fatalf("read race file: %v", err)
	}
	lines := strings.Fields(string(data))
	if len(lines) != 5 {
		t.Fatalf("race file = %q, want 5 lines", data)
	}
	for _, l := range lines {
		if n, err := strconv.ParseInt(l, 10, 64); err != nil || n <= 0 {
			t.Errorf("race line %q: not a positive monotonic stamp (err=%v)", l, err)
		}
	}
	if _, err := os.Stat(filepath.Join(raceDir, "h1")); !os.IsNotExist(err) {
		t.Errorf("unexpected h1 race file")
	}
}

func TestDynServerHTTP2GoClient(t *testing.T) {
	dyn := DynServer(t)
	resp, body := get(t, h2Client(), dyn.TLSBase()+"/?body=h2-body&header=set-cookie:a%3D1%3B%20Path%3D/&header=set-cookie:b%3D2%3B%20Path%3D/")
	if resp.Proto != "HTTP/2.0" {
		t.Errorf("proto = %s, want HTTP/2.0", resp.Proto)
	}
	if resp.StatusCode != 200 || body != "h2-body" {
		t.Errorf("h2: status=%d body=%q", resp.StatusCode, body)
	}
	if got := resp.Header.Values("Set-Cookie"); len(got) != 2 || got[0] != "a=1; Path=/" || got[1] != "b=2; Path=/" {
		t.Errorf("h2 set-cookie = %q", got)
	}
	if resp.ContentLength != 7 {
		t.Errorf("h2 content-length = %d", resp.ContentLength)
	}
}

func TestDynServerHTTP2WireFormat(t *testing.T) {
	dyn := DynServer(t)
	c := dialH2(t, dyn.Port)
	hdrs, body := c.exchange(t, requestFields("/?body=h2-wire&header=set-cookie:a%3D1%3B%20Path%3D/&header=set-cookie:b%3D2%3B%20Path%3D/", net.JoinHostPort(loopback, strconv.Itoa(dyn.Port))))
	if string(body) != "h2-wire" {
		t.Errorf("body = %q", body)
	}
	if got := headerValues(hdrs, ":status"); len(got) != 1 || got[0] != "200" {
		t.Errorf(":status = %q", got)
	}
	if got := headerValues(hdrs, "content-length"); len(got) != 1 || got[0] != "7" {
		t.Errorf("content-length = %q, want one field", got)
	}
	if got := headerValues(hdrs, "set-cookie"); len(got) != 2 || got[0] != "a=1; Path=/" || got[1] != "b=2; Path=/" {
		t.Errorf("set-cookie = %q", got)
	}
	for _, f := range hdrs {
		if f.Name != strings.ToLower(f.Name) {
			t.Errorf("header %q not lowercase on the h2 wire", f.Name)
		}
	}
	_, body = c.exchange(t, requestFields("/?body=h2-second", net.JoinHostPort(loopback, strconv.Itoa(dyn.Port))))
	if string(body) != "h2-second" {
		t.Errorf("second request on the connection: body = %q", body)
	}
}

func TestDynServerHTTP2WithRealCurl(t *testing.T) {
	dyn := DynServer(t)
	fp := ForwardProxy(t, filepath.Join(t.TempDir(), "upstream.jsonl"), "")
	url := dyn.TLSBase() + "/?body=h2-curl-ok&header=Content-Type:application/json"

	r := Curl(t, url, fp.Base(), "--http2", "-o", "/dev/null", "-w", "%{http_code} %{http_version}")
	if r.Stdout != "200 2" || r.ExitCode != 0 {
		t.Errorf("curl --http2 through proxy = %+v, want %q", r, "200 2")
	}
	r = Curl(t, url, fp.Base(), "--http2", "-w", "\ncurl_status=%{http_code}")
	if r.Stdout != "h2-curl-ok\ncurl_status=200" {
		t.Errorf("curl --http2 body = %q, stderr %q", r.Stdout, r.Stderr)
	}
	r = Curl(t, url, fp.Base(), "--http1.1", "-o", "/dev/null", "-w", "%{http_code} %{http_version}")
	if r.Stdout != "200 1.1" || r.ExitCode != 0 {
		t.Errorf("curl --http1.1 through proxy = %+v", r)
	}
	r = Curl(t, url, fp.Base(), "-o", "/dev/null", "-w", "%{http_code} %{http_version}")
	if r.Stdout != "200 2" || r.ExitCode != 0 {
		t.Errorf("curl default through proxy = %+v", r)
	}
}

func TestDynServerWebSocketEcho(t *testing.T) {
	dyn := DynServer(t)
	wsLeg(t, "wss://"+net.JoinHostPort(loopback, strconv.Itoa(dyn.Port))+"/ws?marker-ws-e2e-wss=1")
}

func TestWSEchoPlain(t *testing.T) {
	srv := WSEchoPlain(t)
	wsLeg(t, "ws://"+net.JoinHostPort(loopback, strconv.Itoa(srv.Port))+"/ws?marker-ws-e2e-plain=1")
	resp, body := get(t, http.DefaultClient, srv.Base()+"/?body=plain-http-ok")
	if resp.StatusCode != 200 || body != "plain-http-ok" {
		t.Errorf("plain http: status=%d body=%q", resp.StatusCode, body)
	}
}
