package testfix

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/paths"
)

const loopback = "127.0.0.1"

type Server struct {
	Port int
	Path string
	stop func()
	once sync.Once
}

func (s *Server) Base() string {
	return "http://" + loopback + ":" + strconv.Itoa(s.Port) + s.Path
}

func (s *Server) TLSBase() string {
	return "https://" + loopback + ":" + strconv.Itoa(s.Port)
}

func (s *Server) Stop() { s.once.Do(s.stop) }

func newServer(t *testing.T, ln net.Listener, path string, stop func()) *Server {
	t.Helper()
	s := &Server{Port: ln.Addr().(*net.TCPAddr).Port, Path: path, stop: stop}
	t.Cleanup(s.Stop)
	return s
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", loopback+":0")
	if err != nil {
		t.Fatalf("testfix: listen: %v", err)
	}
	return ln
}

func serveHTTP(t *testing.T, srv *http.Server, tlsMode bool) *Server {
	t.Helper()
	ln := listen(t)
	if tlsMode {
		go srv.ServeTLS(ln, "", "")
	} else {
		go srv.Serve(ln)
	}
	return newServer(t, ln, "", func() {
		ln.Close()
		srv.Close()
	})
}

type CurlResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

func Curl(t *testing.T, url, proxy string, extra ...string) CurlResult {
	t.Helper()
	args := append([]string{"-s", "--max-time", "30", "-x", proxy, "-k", "--proxy-insecure"}, extra...)
	args = append(args, url)
	cmd := exec.Command("curl", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return CurlResult{Stdout: stdout.String(), Stderr: stderr.String()}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return CurlResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: exit.ExitCode()}
	}
	t.Fatalf("testfix: curl: %v", err)
	return CurlResult{}
}

var fixturesDir = sync.OnceValue(func() string {
	_, file, _, _ := runtime.Caller(0)
	abs, err := filepath.Abs(filepath.Join(filepath.Dir(file), "..", "..", "tests", "e2e", "fixtures"))
	if err != nil {
		panic(err)
	}
	return abs
})

func FixturesDir() string { return fixturesDir() }

func TempConfigHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "config-home")
	if err := os.MkdirAll(filepath.Join(home, paths.BaseProfileName), 0o755); err != nil {
		t.Fatalf("testfix: config home: %v", err)
	}
	t.Setenv(paths.ConfigHomeEnv, home)
	return home
}
