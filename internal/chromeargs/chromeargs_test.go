package chromeargs

import (
	"encoding/json"
	"os"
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
