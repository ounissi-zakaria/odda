package upstream

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestDialTunnelSOCKS5RemoteDNSAuthAndSchemes(t *testing.T) {
	site := testfix.FileServer(t, writeTestDir(t, map[string]string{"index.html": "via-socks5-tunnel"}))
	for _, scheme := range []string{"socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "socks5.jsonl")
			sp := testfix.SOCKS5Proxy(t, testfix.SOCKS5Options{
				LogPath:     logPath,
				RequireAuth: "alice:s3cr3t",
				Resolve:     map[string]string{"remote-only.test": "127.0.0.1"},
			})
			up, err := Parse(scheme + "://alice:s3cr3t@127.0.0.1:" + strconv.Itoa(sp.Port))
			if err != nil {
				t.Fatal(err)
			}
			conn, err := DialTunnel(context.Background(), up, 5*time.Second, 5*time.Second, false, "remote-only.test", site.Port)
			if err != nil {
				t.Fatalf("DialTunnel failed: %v", err)
			}
			defer conn.Close()
			if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: remote-only.test\r\nConnection: close\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			resp, err := io.ReadAll(conn)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(resp), "via-socks5-tunnel") {
				t.Fatalf("response = %q", string(resp))
			}
			rawLog, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(rawLog), `"atyp": "fqdn"`) || !strings.Contains(string(rawLog), "remote-only.test:"+strconv.Itoa(site.Port)) {
				t.Fatalf("expected remote fqdn resolution in log: %s", string(rawLog))
			}
		})
	}
}

func TestDialTunnelSOCKS5AuthFallbackAndErrors(t *testing.T) {
	site := testfix.FileServer(t, writeTestDir(t, map[string]string{"index.html": "noauth-ok"}))

	noAuthProxy := testfix.SOCKS5Proxy(t, testfix.SOCKS5Options{})
	upWithCreds, err := Parse("socks5://alice:secret@127.0.0.1:" + strconv.Itoa(noAuthProxy.Port))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := DialTunnel(context.Background(), upWithCreds, 5*time.Second, 5*time.Second, false, "127.0.0.1", site.Port)
	if err != nil {
		t.Fatalf("creds against no-auth SOCKS5 proxy should succeed via 0x00: %v", err)
	}
	conn.Close()

	authProxy := testfix.SOCKS5Proxy(t, testfix.SOCKS5Options{RequireAuth: "alice:secret"})
	upNoCreds, err := Parse("socks5://127.0.0.1:" + strconv.Itoa(authProxy.Port))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DialTunnel(context.Background(), upNoCreds, 5*time.Second, 5*time.Second, false, "127.0.0.1", site.Port); err == nil || !strings.Contains(err.Error(), "authentication") {
		t.Fatalf("no creds against auth proxy err = %v", err)
	}

	upBadCreds, err := Parse("socks5://alice:wrongpass@127.0.0.1:" + strconv.Itoa(authProxy.Port))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DialTunnel(context.Background(), upBadCreds, 5*time.Second, 5*time.Second, false, "127.0.0.1", site.Port); err == nil || !strings.Contains(err.Error(), "authentication") || strings.Contains(err.Error(), "wrongpass") {
		t.Fatalf("bad creds err = %v", err)
	}

	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closedLn.Addr().(*net.TCPAddr).Port
	closedLn.Close()
	upGoodCreds, err := Parse("socks5://alice:secret@127.0.0.1:" + strconv.Itoa(authProxy.Port))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DialTunnel(context.Background(), upGoodCreds, 5*time.Second, 5*time.Second, false, "127.0.0.1", closedPort); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("refused target err = %v", err)
	}
}

func TestDialTunnelHTTPConnectAndRejected(t *testing.T) {
	site := testfix.FileServer(t, writeTestDir(t, map[string]string{"index.html": "via-http-connect"}))
	logPath := filepath.Join(t.TempDir(), "fp.jsonl")
	fp := testfix.ForwardProxy(t, logPath, "me:pass")

	upBad, err := Parse("http://127.0.0.1:" + strconv.Itoa(fp.Port))
	if err != nil {
		t.Fatal(err)
	}
	_, err = DialTunnel(context.Background(), upBad, 5*time.Second, 5*time.Second, false, "127.0.0.1", site.Port)
	var rejected *RejectedError
	if !errors.As(err, &rejected) || rejected.Status != 407 {
		t.Fatalf("expected 407 RejectedError, got %v", err)
	}

	upGood, err := Parse("http://me:pass@127.0.0.1:" + strconv.Itoa(fp.Port))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := DialTunnel(context.Background(), upGood, 5*time.Second, 5*time.Second, false, "127.0.0.1", site.Port)
	if err != nil {
		t.Fatalf("DialTunnel http CONNECT failed: %v", err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := io.ReadAll(bufio.NewReader(conn))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resp), "via-http-connect") {
		t.Fatalf("response = %q", string(resp))
	}
}

func TestDialTunnelCancelAfterReturnAndEmptyPassword(t *testing.T) {
	site := testfix.FileServer(t, writeTestDir(t, map[string]string{"index.html": "cancel-safe-ok"}))
	sp := testfix.SOCKS5Proxy(t, testfix.SOCKS5Options{RequireAuth: "alice:"})
	up, err := Parse("socks5://alice:@127.0.0.1:" + strconv.Itoa(sp.Port))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn, err := DialTunnel(ctx, up, 5*time.Second, 5*time.Second, false, "127.0.0.1", site.Port)
		cancel()
		if err != nil {
			t.Fatalf("iter %d DialTunnel: %v", i, err)
		}
		_, werr := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
		resp, rerr := io.ReadAll(conn)
		conn.Close()
		if werr != nil || rerr != nil || !strings.Contains(string(resp), "cancel-safe-ok") {
			t.Fatalf("iter %d poisoned conn: write=%v read=%v resp=%q", i, werr, rerr, string(resp))
		}
	}
}

func writeTestDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
