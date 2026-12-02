package chromeargs

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func loadGolden(t *testing.T) map[string][]string {
	t.Helper()
	data, err := os.ReadFile("testdata/args.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden map[string][]string
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	return golden
}

func TestBuildMatchesPythonGolden(t *testing.T) {
	golden := loadGolden(t)
	if got := Build("/data/browsers/abcde/profile", ""); !reflect.DeepEqual(got, golden["plain"]) {
		t.Fatalf("plain mismatch:\n got  %q\n want %q", got, golden["plain"])
	}
	if got := Build("/data/browsers/abcde/profile", "http://127.0.0.1:12345"); !reflect.DeepEqual(got, golden["proxy"]) {
		t.Fatalf("proxy mismatch:\n got  %q\n want %q", got, golden["proxy"])
	}
	t.Setenv("PLAYWRIGHT_LEGACY_SCREENSHOT", "1")
	if got := Build("/x", "http://127.0.0.1:1"); !reflect.DeepEqual(got, golden["legacy"]) {
		t.Fatalf("legacy mismatch:\n got  %q\n want %q", got, golden["legacy"])
	}
}

func TestDeliberateExclusionsAndStealth(t *testing.T) {
	args := strings.Join(Build("/p", "http://127.0.0.1:1"), "\n")
	for _, absent := range []string{"--password-store=basic", "--use-mock-keychain"} {
		if strings.Contains(args, absent) {
			t.Fatalf("%s must stay absent", absent)
		}
	}
	if !strings.Contains(args, "--disable-blink-features=AutomationControlled") {
		t.Fatal("stealth switch missing")
	}
	if !strings.Contains(args, "--proxy-bypass-list=<-loopback>") || !strings.Contains(args, "--proxy-server=http://127.0.0.1:1") {
		t.Fatal("proxy flags missing")
	}
	plain := strings.Join(Build("/p", ""), "\n")
	if strings.Contains(plain, "--proxy-server=") || strings.Contains(plain, "--proxy-bypass-list") {
		t.Fatal("proxy flags must be absent without a proxy")
	}
}

func TestBuildLiveParityWithPython(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	python := filepath.Join(root, ".venv", "bin", "python")
	spec := filepath.Join(root, "src", "odda", "chrome_args.py")
	if _, err := os.Stat(python); err != nil {
		t.Skip("python venv not available")
	}
	if _, err := os.Stat(spec); err != nil {
		t.Skip("python spec removed (post-cutover)")
	}
	script := `
import json, os
from odda.chrome_args import build_chrome_args
out = {"plain": build_chrome_args("/data/browsers/abcde/profile"),
       "proxy": build_chrome_args("/data/browsers/abcde/profile", "http://127.0.0.1:12345")}
os.environ["PLAYWRIGHT_LEGACY_SCREENSHOT"] = "1"
out["legacy"] = build_chrome_args("/x", "http://127.0.0.1:1")
print(json.dumps(out))
`
	cmd := exec.Command(python, "-c", script)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "PYTHONPATH=src")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("python: %v", err)
	}
	var want map[string][]string
	if err := json.Unmarshal(stdout.Bytes(), &want); err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{
		"plain": Build("/data/browsers/abcde/profile", ""),
		"proxy": Build("/data/browsers/abcde/profile", "http://127.0.0.1:12345"),
	}
	t.Setenv("PLAYWRIGHT_LEGACY_SCREENSHOT", "1")
	got["legacy"] = Build("/x", "http://127.0.0.1:1")
	for k := range want {
		if !reflect.DeepEqual(got[k], want[k]) {
			t.Fatalf("%s differs from chrome_args.py:\n got  %q\n want %q", k, got[k], want[k])
		}
	}
}
