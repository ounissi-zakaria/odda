package testfix

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const step1Head = "HTTP/1.1 200 OK\r\nContent-Length: 8\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\nstep1-ok"

func TestCloseAfterFirstServer(t *testing.T) {
	srv := CloseAfterFirstServer(t)
	data := rawHTTP(t, srv.Port, "GET /a?body=pa1-ok&status=200 HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"+
		"GET /b HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: keep-alive\r\n\r\n")
	if want := "HTTP/1.1 200 OK\r\nContent-Length: 6\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\npa1-ok"; data != want {
		t.Errorf("pipelined pair = %q, want exactly the first answer %q", data, want)
	}
	if data := rawHTTP(t, srv.Port, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); data != step1Head {
		t.Errorf("defaults = %q, want %q", data, step1Head)
	}
	if data := rawHTTP(t, srv.Port, "GET /?status=404&body=nope HTTP/1.1\r\nHost: x\r\n\r\n"); data != "HTTP/1.1 404 OK\r\nContent-Length: 4\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\nnope" {
		t.Errorf("status/body = %q", data)
	}
	c := dial(t, srv.Port)
	c.(*net.TCPConn).CloseWrite()
	silent, err := io.ReadAll(c)
	if err != nil || len(silent) != 0 {
		t.Errorf("silent connection: data=%q err=%v", silent, err)
	}
}

func TestCloseWithoutResponseServer(t *testing.T) {
	srv := CloseWithoutResponseServer(t)
	c := dial(t, srv.Port)
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); err == nil {
		data, _ := io.ReadAll(c)
		if len(data) != 0 {
			t.Errorf("server wrote %q, want nothing", data)
		}
	}
}

func TestForwardProxyAbsoluteForm(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := ForwardProxy(t, logPath, "")
	site := FileServer(t, writeSite(t, map[string]string{"index.html": "upstream-http-chain"}))

	r := Curl(t, site.Base()+"/?marker=up-chain-http", fp.Base(), "-w", "%{http_code}")
	if !strings.HasSuffix(r.Stdout, "200") || !strings.Contains(r.Stdout, "upstream-http-chain") {
		t.Errorf("curl through upstream = %+v", r)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	want := `{"kind": "request", "line": "GET ` + site.Base() + `/?marker=up-chain-http HTTP/1.1"}` + "\n"
	if string(raw) != want {
		t.Errorf("log = %q, want %q", raw, want)
	}
	resp := rawHTTP(t, fp.Port, "GET "+site.Base()+"/?marker=raw HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	if !strings.HasPrefix(resp, "HTTP/1.1 200 OK\r\n") || !strings.HasSuffix(resp, "upstream-http-chain") {
		t.Errorf("raw fetch through upstream = %q", resp)
	}
	entries := readLog(t, logPath)
	if len(entries) != 2 || entries[1]["line"] != "GET "+site.Base()+"/?marker=raw HTTP/1.1" {
		t.Errorf("log entries = %v", entries)
	}
}

func TestForwardProxyStripsConnectionHeader(t *testing.T) {
	origin := listenRaw(t, func(c net.Conn) {
		readUntilHeadEnd(c)
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nConnection: keep-alive\r\nX-Keep: yes\r\nContent-Length: 8\r\n\r\nstripped")
	})
	fp := ForwardProxy(t, filepath.Join(t.TempDir(), "upstream.jsonl"), "")
	originURL := origin.Base() + "/?marker=strip"
	resp := rawHTTP(t, fp.Port, "GET "+originURL+" HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	if !strings.HasPrefix(resp, "HTTP/1.1 200 OK\r\n") || !strings.Contains(resp, "\r\nX-Keep: yes\r\n") || !strings.HasSuffix(resp, "\r\n\r\nstripped") {
		t.Errorf("through upstream = %q", resp)
	}
	if strings.Contains(strings.ToLower(resp), "connection:") {
		t.Errorf("connection header not stripped: %q", resp)
	}
}

func TestForwardProxyConnectTunnel(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := ForwardProxy(t, logPath, "")
	dyn := DynServer(t)
	resp, body := get(t, proxiedClient(t, fp.Base()), dyn.TLSBase()+"/?body=upstream-connect-ok")
	if resp.StatusCode != 200 || body != "upstream-connect-ok" {
		t.Errorf("https through upstream: status=%d body=%q", resp.StatusCode, body)
	}
	entries := readLog(t, logPath)
	want := "CONNECT " + net.JoinHostPort(loopback, strconv.Itoa(dyn.Port)) + " HTTP/1.1"
	if len(entries) != 1 || entries[0]["kind"] != "connect" || entries[0]["line"] != want {
		t.Errorf("log = %v, want one connect %q", entries, want)
	}
}

func TestForwardProxyAuth(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := ForwardProxy(t, logPath, "me:secret")
	site := FileServer(t, writeSite(t, map[string]string{"index.html": "auth-chain-body"}))

	r := Curl(t, site.Base()+"/?marker=up-auth-missing", fp.Base(), "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "407" {
		t.Errorf("no credentials: stdout = %q, want 407", r.Stdout)
	}
	entries := readLog(t, logPath)
	if len(entries) != 1 || entries[0]["kind"] != "reject" || !strings.Contains(entries[0]["line"].(string), "up-auth-missing") {
		t.Errorf("log = %v, want one reject", entries)
	}

	resp := rawHTTP(t, fp.Port, "GET "+site.Base()+"/?marker=wrong HTTP/1.1\r\nHost: 127.0.0.1\r\nProxy-Authorization: Basic d3Jvbmc6cHc=\r\n\r\n")
	if want := "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"fp\"\r\nContent-Length: 0\r\n\r\n"; resp != want {
		t.Errorf("wrong credentials = %q, want %q", resp, want)
	}

	resp = rawHTTP(t, fp.Port, "GET "+site.Base()+"/?marker=up-auth-ok HTTP/1.1\r\nHost: 127.0.0.1\r\nProxy-Authorization: Basic bWU6c2VjcmV0\r\n\r\n")
	if !strings.HasPrefix(resp, "HTTP/1.1 200 OK\r\n") || !strings.HasSuffix(resp, "auth-chain-body") {
		t.Errorf("right credentials = %q", resp)
	}

	c := dial(t, fp.Port)
	if _, err := io.WriteString(c, "CONNECT 127.0.0.1:1 HTTP/1.1\r\nHost: 127.0.0.1:1\r\nProxy-Authorization: Basic bWU6c2VjcmV0\r\n\r\n"); err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	data, _ := io.ReadAll(c)
	if !strings.HasPrefix(string(data), "HTTP/1.1 200 Connection established\r\n\r\n") {
		t.Errorf("CONNECT with credentials = %q", data)
	}
	entries = readLog(t, logPath)
	if len(entries) != 4 || entries[3]["kind"] != "connect" || entries[3]["line"] != "CONNECT 127.0.0.1:1 HTTP/1.1" {
		t.Errorf("log = %v, want the CONNECT logged last", entries)
	}

	c = dial(t, fp.Port)
	io.WriteString(c, "CONNECT 127.0.0.1:1 HTTP/1.1\r\nHost: 127.0.0.1:1\r\n\r\n")
	data, _ = io.ReadAll(c)
	if !strings.HasPrefix(string(data), "HTTP/1.1 407 Proxy Authentication Required\r\n") {
		t.Errorf("CONNECT without credentials = %q", data)
	}
}

func TestForwardProxyPOSTBodyThenNextRequest(t *testing.T) {
	origin := WSEchoPlain(t)
	fp := ForwardProxy(t, filepath.Join(t.TempDir(), "upstream.jsonl"), "")
	o := origin.Base()
	resp := rawHTTP(t, fp.Port, "POST "+o+"/?body=posted HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 10\r\n\r\ncoupon=X20"+
		"GET "+o+"/?body=next HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	if strings.Count(resp, "HTTP/1.1 200 ") != 2 {
		t.Errorf("want two responses, got %q", resp)
	}
	if !strings.Contains(resp, "\r\n\r\npostedHTTP/1.1 200 ") || !strings.HasSuffix(resp, "\r\n\r\nnext") {
		t.Errorf("responses out of order or body misframed: %q", resp)
	}
}

func TestForwardProxyDeadOrigin(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := ForwardProxy(t, logPath, "")
	dead := "http://" + net.JoinHostPort(loopback, "1") + "/"
	c := dial(t, fp.Port)
	io.WriteString(c, "GET "+dead+" HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	data, err := io.ReadAll(c)
	if err != nil || len(data) != 0 {
		t.Errorf("dead origin: data=%q err=%v, want clean close", data, err)
	}
	entries := readLog(t, logPath)
	if len(entries) != 1 || entries[0]["line"] != "GET "+dead+" HTTP/1.1" {
		t.Errorf("log = %v", entries)
	}
}
