// See ADR-0030, ADR-0032.
package browser

import (
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/ounissi-zakaria/odda/internal/dynamic"
	"github.com/ounissi-zakaria/odda/internal/paths"
)

var browserTokenRe = regexp.MustCompile(`^[a-z]{5}$`)

var (
	seedJunkRoot = map[string]bool{
		"component_crx_cache": true, "optimization_guide_model_store": true,
		"optimization_guide_prediction_model_downloads": true, "WasmTtsEngine": true,
		"Safe Browsing": true, "OnDeviceHeadSuggestModel": true, "ZxcvbnData": true,
		"GPUPersistentCache": true, "GraphiteDawnCache": true, "GrShaderCache": true,
		"ShaderCache": true, "CertificateRevocation": true, "Crashpad": true,
		"BrowserMetrics": true, "MEIPreload": true, "OptimizationHints": true,
		"extensions_crx_cache": true,
	}
	seedJunkProfile = map[string]bool{
		"Cache": true, "Code Cache": true, "Media Cache": true, "GPUCache": true,
		"DawnWebGPUCache": true, "DawnGraphiteCache": true, "GraphiteDawnCache": true, "ShaderCache": true,
	}
)

func baseProfileDir(cfgHome string) string {
	return filepath.Join(cfgHome, paths.BaseProfileName)
}

func slimBaseProfile(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for name := range seedJunkRoot {
		_ = os.RemoveAll(filepath.Join(base, name))
	}
	for _, entry := range entries {
		if !entry.IsDir() || (entry.Name() != "Default" && !strings.HasPrefix(entry.Name(), "Profile ")) {
			continue
		}
		for name := range seedJunkProfile {
			_ = os.RemoveAll(filepath.Join(base, entry.Name(), name))
		}
	}
}

func FindChromeExecutable() (string, error) {
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", errors.New("No Chrome or Chromium executable found on PATH")
}

func InitChromeProfile(cfgHome string) (map[string]any, error) {
	chrome, err := FindChromeExecutable()
	if err != nil {
		return nil, err
	}
	profileDir := baseProfileDir(cfgHome)
	if _, err := os.Stat(filepath.Join(profileDir, "SingletonLock")); err == nil {
		return nil, fmt.Errorf("Profile directory %s appears to be locked by another Chrome instance. Close it first.", profileDir)
	}
	if err := os.MkdirAll(profileDir, 0o777); err != nil {
		return nil, err
	}
	args := []string{chrome, "--user-data-dir=" + profileDir, "--no-first-run", "--no-default-browser-check"}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("Command %s returned non-zero exit status %d.", reprList(args), exitErr.ExitCode())
		}
		return nil, err
	}
	slimBaseProfile(profileDir)
	return map[string]any{"chrome": chrome, "profile_dir": profileDir, "status": "closed"}, nil
}

func reprList(items []string) string {
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = pyjson.Repr(it)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func newBrowserToken(taken func(string) bool) (string, error) {
	for {
		var buf [5]byte
		for i := range buf {
			n, err := rand.Int(rand.Reader, big.NewInt(26))
			if err != nil {
				return "", err
			}
			buf[i] = byte('a' + n.Int64())
		}
		token := string(buf[:])
		if !taken(token) {
			return token, nil
		}
	}
}

func copyTree(dst, src string) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return
	}
	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())
		info, err := os.Stat(srcPath)
		if err != nil {
			continue
		}
		if info.IsDir() {
			if err := os.MkdirAll(dstPath, info.Mode().Perm()|0o700); err != nil {
				continue
			}
			copyTree(dstPath, srcPath)
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		in, err := os.Open(srcPath)
		if err != nil {
			continue
		}
		out, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			in.Close()
			continue
		}
		_, _ = io.Copy(out, in)
		in.Close()
		out.Close()
	}
}

// See ADR-0032.
func prepareRecordProfile(dataDir, cfgHome, browserID string) (string, error) {
	profileDir := dynamic.RecordProfileDir(dataDir, browserID)
	if info, err := os.Stat(profileDir); err == nil && info.IsDir() {
		return profileDir, nil
	}
	if err := os.MkdirAll(profileDir, 0o777); err != nil {
		return "", err
	}
	base := baseProfileDir(cfgHome)
	if info, err := os.Stat(base); err == nil && info.IsDir() {
		copyTree(profileDir, base)
	}
	return profileDir, nil
}

// See ADR-0032.
func singletonLockPID(profileDir string) (int, bool) {
	target, err := os.Readlink(filepath.Join(profileDir, "SingletonLock"))
	if err != nil {
		return 0, false
	}
	idx := strings.LastIndex(target, "-")
	if idx < 0 || idx == len(target)-1 {
		return 0, false
	}
	digits := target[idx+1:]
	pid := 0
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
		pid = pid*10 + int(digits[i]-'0')
	}
	return pid, true
}

// See ADR-0032.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// See ADR-0032.
func openElsewhere(profileDir string) bool {
	pid, ok := singletonLockPID(profileDir)
	return ok && processAlive(pid)
}
