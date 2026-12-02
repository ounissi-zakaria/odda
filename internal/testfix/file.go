package testfix

import (
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

var slowPNG = mustHex("89504e470d0a1a0a0000000d49484452000000010000000108060000001f15c4" +
	"890000000d49444154789c63f8ffff3f0005fe02fe2c40840000000049454e44" +
	"ae426082")

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func FileServer(t *testing.T, dir string) *Server {
	t.Helper()
	return serveHTTP(t, &http.Server{Handler: simpleFileServer(dir)}, false)
}

func simpleFileServer(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := path.Clean("/" + r.URL.Path)
		if strings.HasSuffix(clean, "/index.html") {
			clean = strings.TrimSuffix(clean, "index.html")
		}
		if !strings.HasSuffix(clean, "/") {
			if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(clean))); err == nil && st.IsDir() {
				clean += "/"
			}
		}
		r.URL.Path = clean
		files.ServeHTTP(w, r)
	})
}

func FixtureSite(t *testing.T, filenames []string, indexBody string) *Server {
	t.Helper()
	root := t.TempDir()
	site := filepath.Join(root, "site1")
	if err := os.Mkdir(site, 0o755); err != nil {
		t.Fatalf("testfix: site dir: %v", err)
	}
	for _, name := range filenames {
		if err := os.Symlink(filepath.Join(FixturesDir(), name), filepath.Join(site, name)); err != nil {
			t.Fatalf("testfix: symlink %s: %v", name, err)
		}
	}
	if indexBody != "" {
		idx := filepath.Join(site, "index.html")
		if err := os.Remove(idx); err != nil && !os.IsNotExist(err) {
			t.Fatalf("testfix: unlink index.html: %v", err)
		}
		if err := os.WriteFile(idx, []byte(indexBody), 0o644); err != nil {
			t.Fatalf("testfix: index.html: %v", err)
		}
	}
	s := FileServer(t, root)
	s.Path = "/site1"
	return s
}

func SlowLoadServer(t *testing.T, siteDir string) *Server {
	t.Helper()
	done := make(chan struct{})
	files := simpleFileServer(siteDir)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/slow-image" {
			q, _ := url.ParseQuery(r.URL.RawQuery)
			sleep, _ := strconv.ParseFloat(q.Get("sleep"), 64)
			if sleep > 0 {
				select {
				case <-time.After(time.Duration(sleep * float64(time.Second))):
				case <-done:
					return
				}
			}
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", strconv.Itoa(len(slowPNG)))
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			w.Write(slowPNG)
			return
		}
		files.ServeHTTP(w, r)
	})}
	t.Cleanup(func() { close(done) })
	return serveHTTP(t, srv, false)
}
