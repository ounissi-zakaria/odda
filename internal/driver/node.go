// See ADR-0047, ADR-0056.
package driver

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	nodeVersion   = "24.21.0"
	nodeMinMajor  = 20
	nodeEnv       = "ODDA_NODE"
	nodeMirrorEnv = "NODE_MIRROR"
	nodeProbeTTL  = 5 * time.Second
	nodeFetchTTL  = 10 * time.Minute
)

var (
	nodeDist = "https://nodejs.org/dist"
	nodeSHA  = map[string]string{
		"linux-x64":    "6e1db87ef58b8819e5d5402eff1536491b18edd8eb7bee5ef7897876e88dc5ff",
		"linux-arm64":  "724282c3b43aec998aa9527380465b45d229e021b58035f5f4f63095eabfe5d5",
		"darwin-x64":   "1462cb3b3046b815cf8ea436d3da450ec1a9f11dac7e5a46b0ada5305d7e8097",
		"darwin-arm64": "bed7eea5325e1108f32ce5228ddd6a5f0f08a499ee42aa7442aea583702f6057",
		"win-x64":      "158f7685b44de51f6c0df1d153526cbcd3e1bc739a8dfc607721cef75de9e541",
		"win-arm64":    "8779b1bde1d39f8d420e3b57aa657b39891af434d3de44a919044cec06785921",
	}
)

func resolveNode(ctx context.Context) (string, error) {
	if bin := os.Getenv(nodeEnv); bin != "" {
		major, err := nodeMajor(ctx, bin)
		if err != nil {
			return "", fmt.Errorf("driver: %s=%s: %v", nodeEnv, bin, err)
		}
		if major < nodeMinMajor {
			return "", fmt.Errorf("driver: %s=%s is Node.js v%d; the browser driver needs %d or later", nodeEnv, bin, major, nodeMinMajor)
		}
		return bin, nil
	}
	if bin, err := exec.LookPath("node"); err == nil {
		if major, err := nodeMajor(ctx, bin); err == nil && major >= nodeMinMajor {
			return bin, nil
		}
	}
	base, err := cacheBase()
	if err != nil {
		return "", err
	}
	dest := filepath.Join(base, "node", "v"+nodeVersion)
	if exe, err := cachedNode(dest); err == nil {
		return exe, nil
	}
	exe, err := installNode(ctx, dest)
	if err != nil {
		return "", fmt.Errorf("driver: no Node.js %d+ on PATH and the pinned Node.js v%s could not be fetched: %v — install Node.js %d+ or point %s at a node binary", nodeMinMajor, nodeVersion, err, nodeMinMajor, nodeEnv)
	}
	return exe, nil
}

func nodePlatform() string {
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x64"
	case "386":
		arch = "x86"
	}
	osName := runtime.GOOS
	if osName == "windows" {
		osName = "win"
	}
	return osName + "-" + arch
}

func nodeVersionOf(ctx context.Context, bin string) (string, error) {
	pctx, cancel := context.WithTimeout(ctx, nodeProbeTTL)
	defer cancel()
	out, err := exec.CommandContext(pctx, bin, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("running %s --version: %v", bin, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func nodeMajor(ctx context.Context, bin string) (int, error) {
	v, err := nodeVersionOf(ctx, bin)
	if err != nil {
		return 0, err
	}
	major, err := strconv.Atoi(strings.TrimPrefix(strings.SplitN(v, ".", 2)[0], "v"))
	if err != nil {
		return 0, fmt.Errorf("%s reports %q, not a Node.js version", bin, v)
	}
	return major, nil
}

func cachedNode(dest string) (string, error) {
	exe := filepath.Join(dest, nodeBinName())
	info, err := os.Stat(exe)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file", exe)
	}
	return exe, nil
}

func nodeBinName() string {
	if runtime.GOOS == "windows" {
		return "node.exe"
	}
	return "node"
}

func installNode(ctx context.Context, dest string) (string, error) {
	plat := nodePlatform()
	want, ok := nodeSHA[plat]
	if !ok {
		return "", fmt.Errorf("no pinned Node.js v%s build for %s", nodeVersion, plat)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(filepath.Dir(dest), ".staging-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	ext := "tar.gz"
	if runtime.GOOS == "windows" {
		ext = "zip"
	}
	archive := filepath.Join(staging, "node-archive")
	url := fmt.Sprintf("%s/v%s/node-v%s-%s.%s", nodeMirror(), nodeVersion, nodeVersion, plat, ext)
	if err := fetchVerified(ctx, url, want, archive); err != nil {
		return "", err
	}
	bin := filepath.Join(staging, nodeBinName())
	member := "node-v" + nodeVersion + "-" + plat + "/"
	if runtime.GOOS == "windows" {
		member += "node.exe"
	} else {
		member += "bin/node"
	}
	if err := unpack(archive, member, bin); err != nil {
		return "", err
	}
	os.Remove(archive)
	if err := os.Chmod(bin, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(staging, dest); err != nil {
		if exe, cerr := cachedNode(dest); cerr == nil {
			return exe, nil
		}
		return "", fmt.Errorf("installing into %s: %v", dest, err)
	}
	exe := filepath.Join(dest, nodeBinName())
	if v, err := nodeVersionOf(ctx, exe); err != nil || v != "v"+nodeVersion {
		os.RemoveAll(dest)
		return "", fmt.Errorf("the fetched Node.js v%s does not run on this machine (%v)", nodeVersion, err)
	}
	return exe, nil
}

func nodeMirror() string {
	if m := strings.TrimRight(os.Getenv(nodeMirrorEnv), "/"); m != "" {
		return m
	}
	return nodeDist
}

func fetchVerified(ctx context.Context, url, sum, dst string) error {
	fctx, cancel := context.WithTimeout(ctx, nodeFetchTTL)
	defer cancel()
	req, err := http.NewRequestWithContext(fctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: nodeFetchTTL}).Do(req)
	if err != nil {
		return fmt.Errorf("fetching %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetching %s: %s", url, resp.Status)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		f.Close()
		return fmt.Errorf("fetching %s: %v", url, err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != sum {
		return fmt.Errorf("fetching %s: checksum mismatch (want %s, got %s)", url, sum, got)
	}
	return nil
}

func unpack(archive, member, dst string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	var src io.Reader
	if runtime.GOOS == "windows" {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		zr, err := zip.NewReader(f, info.Size())
		if err != nil {
			return fmt.Errorf("reading %s: %v", archive, err)
		}
		for _, zf := range zr.File {
			if zf.Name == member {
				rc, err := zf.Open()
				if err != nil {
					return err
				}
				defer rc.Close()
				src = rc
				break
			}
		}
	} else {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("reading %s: %v", archive, err)
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("reading %s: %v", archive, err)
			}
			if h.Name == member && h.Typeflag == tar.TypeReg {
				src = tr
				break
			}
		}
	}
	if src == nil {
		return fmt.Errorf("%s not found in %s", member, archive)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
