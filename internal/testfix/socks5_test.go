package testfix

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	xproxy "golang.org/x/net/proxy"
)

func TestSOCKS5ProxyNoAuthAuthAndRemoteResolve(t *testing.T) {
	site := FileServer(t, writeSite(t, map[string]string{"index.html": "socks5-fixture-ok"}))
	logPath := filepath.Join(t.TempDir(), "socks5.jsonl")
	sp := SOCKS5Proxy(t, SOCKS5Options{
		LogPath:     logPath,
		RequireAuth: "alice:secret",
		Resolve:     map[string]string{"remote-only.test": "127.0.0.1"},
	})

	spAddr := "127.0.0.1:" + strconv.Itoa(sp.Port)
	siteAddr := "127.0.0.1:" + strconv.Itoa(site.Port)
	badDialer, err := xproxy.SOCKS5("tcp", spAddr, nil, xproxy.Direct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := badDialer.Dial("tcp", siteAddr); err == nil {
		t.Fatal("unauthenticated dial succeeded")
	}

	dialer, err := xproxy.SOCKS5("tcp", spAddr, &xproxy.Auth{User: "alice", Password: "secret"}, xproxy.Direct)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{Dial: dialer.Dial}}
	resp, err := client.Get("http://remote-only.test:" + strconv.Itoa(site.Port) + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "socks5-fixture-ok" {
		t.Fatalf("status=%d body=%q", resp.StatusCode, string(body))
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `"kind": "reject"`) {
		t.Fatalf("missing reject entry: %s", text)
	}
	if !strings.Contains(text, `"atyp": "fqdn"`) || !strings.Contains(text, "remote-only.test:"+strconv.Itoa(site.Port)) {
		t.Fatalf("missing fqdn connect entry: %s", text)
	}
}
