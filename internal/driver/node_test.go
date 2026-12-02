package driver

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func skipUnlessUnix(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in node is a shell script")
	}
}

func isolatedNodeEnv(t *testing.T, pathDir string) string {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv(nodeEnv, "")
	t.Setenv(nodeMirrorEnv, "")
	t.Setenv("PATH", pathDir)
	return cache
}

func writeFakeNode(t *testing.T, dir, version string) string {
	t.Helper()
	path := filepath.Join(dir, "node")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho "+version+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeNodeArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\necho v" + nodeVersion + "\n")
	member := "node-v" + nodeVersion + "-" + nodePlatform() + "/bin/node"
	if err := tw.WriteHeader(&tar.Header{Name: member, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func serveArchive(t *testing.T, body []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v"+nodeVersion+"/node-v"+nodeVersion+"-"+nodePlatform()+".tar.gz" {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func pinDist(t *testing.T, srv *httptest.Server, sum string) {
	t.Helper()
	plat := nodePlatform()
	oldDist, oldSHA := nodeDist, nodeSHA[plat]
	nodeDist, nodeSHA[plat] = srv.URL, sum
	t.Cleanup(func() { nodeDist, nodeSHA[plat] = oldDist, oldSHA })
}

func TestResolveNodeHonorsODDANode(t *testing.T) {
	skipUnlessUnix(t)
	dir := t.TempDir()
	isolatedNodeEnv(t, t.TempDir())
	path := writeFakeNode(t, dir, "v20.0.0")
	t.Setenv(nodeEnv, path)
	if got, err := resolveNode(context.Background()); err != nil || got != path {
		t.Fatalf("resolveNode = %q, %v; want %q", got, err, path)
	}
	old := writeFakeNode(t, dir, "v18.19.0")
	t.Setenv(nodeEnv, old)
	if _, err := resolveNode(context.Background()); err == nil || !strings.Contains(err.Error(), "needs 20 or later") {
		t.Fatalf("old ODDA_NODE: %v", err)
	}
	t.Setenv(nodeEnv, filepath.Join(dir, "missing"))
	if _, err := resolveNode(context.Background()); err == nil {
		t.Fatal("ODDA_NODE pointing at nothing resolved")
	}
}

func TestResolveNodePrefersPathNodeAndNeverDownloads(t *testing.T) {
	skipUnlessUnix(t)
	dir := t.TempDir()
	path := writeFakeNode(t, dir, "v20.1.2")
	isolatedNodeEnv(t, dir)
	srv, hits := serveArchive(t, fakeNodeArchive(t))
	pinDist(t, srv, "unused")
	got, err := resolveNode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if same, _ := filepath.EvalSymlinks(got); err != nil || same != path {
		t.Fatalf("resolveNode = %q, %v; want %q", got, err, path)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("fetched %d time(s) although PATH has a usable node", n)
	}
}

func TestResolveNodeDownloadsThePinnedBuildWhenPathIsOld(t *testing.T) {
	skipUnlessUnix(t)
	old := writeFakeNode(t, t.TempDir(), "v18.19.0")
	cache := isolatedNodeEnv(t, filepath.Dir(old))
	archive := fakeNodeArchive(t)
	sum := sha256.Sum256(archive)
	srv, hits := serveArchive(t, archive)
	pinDist(t, srv, hex.EncodeToString(sum[:]))
	got, err := resolveNode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cache, "odda", "node", "v"+nodeVersion, "node")
	if got != want {
		t.Fatalf("resolveNode = %q, want %q", got, want)
	}
	if v, err := nodeVersionOf(context.Background(), got); err != nil || v != "v"+nodeVersion {
		t.Fatalf("fetched node reports %q, %v", v, err)
	}
	if info, err := os.Stat(got); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("fetched node not executable: %v %v", info, err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("fetched %d time(s), want 1", n)
	}
	if again, err := resolveNode(context.Background()); err != nil || again != want {
		t.Fatalf("second resolve = %q, %v", again, err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("cached resolve fetched again (%d hits)", n)
	}
}

func TestResolveNodeRejectsATamperedArchive(t *testing.T) {
	skipUnlessUnix(t)
	isolatedNodeEnv(t, t.TempDir())
	right := sha256.Sum256(fakeNodeArchive(t))
	srv, _ := serveArchive(t, []byte("not node"))
	pinDist(t, srv, hex.EncodeToString(right[:]))
	_, err := resolveNode(context.Background())
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("tampered archive: %v", err)
	}
	base, err := cacheBase()
	if err != nil {
		t.Fatal(err)
	}
	nodeRoot := filepath.Join(base, "node")
	if entries, _ := os.ReadDir(nodeRoot); len(entries) != 0 {
		t.Fatalf("left behind in %s: %v", nodeRoot, entries)
	}
}

func TestResolveNodeWithoutNodeOrNetworkNamesBothRemedies(t *testing.T) {
	skipUnlessUnix(t)
	isolatedNodeEnv(t, t.TempDir())
	t.Setenv(nodeMirrorEnv, "http://127.0.0.1:1")
	_, err := resolveNode(context.Background())
	if err == nil {
		t.Fatal("resolved without node or network")
	}
	for _, want := range []string{"Node.js 20+ on PATH", nodeEnv, "v" + nodeVersion} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
}

func TestResolveNodeHonorsNodeMirror(t *testing.T) {
	skipUnlessUnix(t)
	isolatedNodeEnv(t, t.TempDir())
	archive := fakeNodeArchive(t)
	sum := sha256.Sum256(archive)
	srv, hits := serveArchive(t, archive)
	pinDist(t, srv, hex.EncodeToString(sum[:]))
	t.Setenv(nodeMirrorEnv, srv.URL+"/")
	if _, err := resolveNode(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("mirror served %d request(s), want 1", n)
	}
}
