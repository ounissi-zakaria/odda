package testfix

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/paths"
)

func TestServerURLsAndStop(t *testing.T) {
	srv := FileServer(t, t.TempDir())
	port := strconv.Itoa(srv.Port)
	if srv.Path != "" {
		t.Errorf("Path = %q, want empty", srv.Path)
	}
	if want := "http://" + loopback + ":" + port; srv.Base() != want {
		t.Errorf("Base() = %q, want %q", srv.Base(), want)
	}
	if want := "https://" + loopback + ":" + port; srv.TLSBase() != want {
		t.Errorf("TLSBase() = %q, want %q", srv.TLSBase(), want)
	}
	srv.Path = "/site1"
	if want := "http://" + loopback + ":" + port + "/site1"; srv.Base() != want {
		t.Errorf("Base() with path = %q, want %q", srv.Base(), want)
	}
	if want := "https://" + loopback + ":" + port; srv.TLSBase() != want {
		t.Errorf("TLSBase() with path = %q, want %q", srv.TLSBase(), want)
	}
	srv.Stop()
	srv.Stop()
	c, err := net.DialTimeout("tcp", net.JoinHostPort(loopback, port), time.Second)
	if err == nil {
		c.Close()
		t.Errorf("server still accepting after Stop")
	}
}

func TestFixturesDir(t *testing.T) {
	dir := FixturesDir()
	if !filepath.IsAbs(dir) {
		t.Errorf("FixturesDir() = %q, want absolute", dir)
	}
	if filepath.Base(dir) != "fixtures" || filepath.Base(filepath.Dir(dir)) != "e2e" {
		t.Errorf("FixturesDir() = %q, want tests/e2e/fixtures", dir)
	}
	for _, name := range []string{"index.html", "dyn_asgi.py", "rules"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("fixtures missing %s: %v", name, err)
		}
	}
}

func TestTempConfigHome(t *testing.T) {
	home := TempConfigHome(t)
	if !filepath.IsAbs(home) {
		t.Errorf("TempConfigHome() = %q, want absolute", home)
	}
	if os.Getenv(paths.ConfigHomeEnv) != home {
		t.Errorf("%s = %q, want %q", paths.ConfigHomeEnv, os.Getenv(paths.ConfigHomeEnv), home)
	}
	st, err := os.Stat(filepath.Join(home, "chrome-profile"))
	if err != nil || !st.IsDir() {
		t.Errorf("chrome-profile: stat err=%v, dir=%v", err, st != nil && st.IsDir())
	}
	if paths.ConfigHome() != home || paths.BaseProfileDir() != filepath.Join(home, "chrome-profile") {
		t.Errorf("paths.ConfigHome()=%q BaseProfileDir()=%q, home=%q", paths.ConfigHome(), paths.BaseProfileDir(), home)
	}
}

func TestSelfSignedCert(t *testing.T) {
	cert, key := SelfSignedCert(t)
	pemCert, err := os.ReadFile(cert)
	if err != nil {
		t.Fatalf("read cert: %v", err)
	}
	pemKey, err := os.ReadFile(key)
	if err != nil {
		t.Fatalf("read key: %v", err)
	}
	cert2, key2 := SelfSignedCert(t)
	b, _ := os.ReadFile(cert2)
	if string(b) != string(pemCert) {
		t.Errorf("cert not shared across calls")
	}
	b, _ = os.ReadFile(key2)
	if string(b) != string(pemKey) {
		t.Errorf("key not shared across calls")
	}
	block, _ := pem.Decode(pemCert)
	if block == nil {
		t.Fatalf("cert is not PEM")
	}
	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	if parsed.Subject.CommonName != "127.0.0.1" || len(parsed.IPAddresses) != 1 || parsed.IPAddresses[0].String() != "127.0.0.1" {
		t.Errorf("cert identity: CN=%q IPs=%v", parsed.Subject.CommonName, parsed.IPAddresses)
	}
	if parsed.NotAfter.Sub(parsed.NotBefore) != 25*time.Hour {
		t.Errorf("validity = %v, want 25h", parsed.NotAfter.Sub(parsed.NotBefore))
	}
	pair, err := tls.X509KeyPair(pemCert, pemKey)
	if err != nil {
		t.Fatalf("load key pair: %v", err)
	}
	if len(pair.Certificate) != 1 {
		t.Errorf("leaf certs = %d, want 1", len(pair.Certificate))
	}
}

func TestCurl(t *testing.T) {
	dir := writeSite(t, map[string]string{"index.html": "curl-body"})
	site := FileServer(t, dir)
	fp := ForwardProxy(t, filepath.Join(t.TempDir(), "upstream.jsonl"), "")

	r := Curl(t, site.Base()+"/index.html", fp.Base())
	if r.Stdout != "curl-body" || r.Stderr != "" || r.ExitCode != 0 {
		t.Errorf("Curl = %+v, want stdout %q exit 0", r, "curl-body")
	}
	r = Curl(t, site.Base()+"/index.html", fp.Base(), "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "200" || r.ExitCode != 0 {
		t.Errorf("Curl -w = %+v, want stdout 200", r)
	}
	r = Curl(t, site.Base()+"/missing", fp.Base(), "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "404" || r.ExitCode != 0 {
		t.Errorf("Curl 404 = %+v, want stdout 404 and exit 0", r)
	}
	r = Curl(t, "http://"+loopback+":1/", fp.Base())
	if r.ExitCode == 0 || r.Stdout != "" {
		t.Errorf("Curl dead origin = %+v, want non-zero exit and empty stdout", r)
	}
}
