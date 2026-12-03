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

func TestBuildMatchesGolden(t *testing.T) {
	golden := loadGolden(t)
	if got := Build("/data/browsers/abcde/profile", "", ""); !reflect.DeepEqual(got, golden["plain"]) {
		t.Fatalf("plain mismatch:\n got  %q\n want %q", got, golden["plain"])
	}
	const caSPKI = "HUTykbRGaoWR+vHTRk1OROpfBZLmwJZhjZ1Z8jO0Izo="
	if got := Build("/data/browsers/abcde/profile", "http://127.0.0.1:12345", caSPKI); !reflect.DeepEqual(got, golden["proxyCA"]) {
		t.Fatalf("proxy+CA mismatch:\n got  %q\n want %q", got, golden["proxyCA"])
	}
	t.Setenv("PLAYWRIGHT_LEGACY_SCREENSHOT", "1")
	if got := Build("/x", "http://127.0.0.1:1", caSPKI); !reflect.DeepEqual(got, golden["legacy"]) {
		t.Fatalf("legacy mismatch:\n got  %q\n want %q", got, golden["legacy"])
	}
}

func TestCAAllowlistFollowsProxy(t *testing.T) {
	const caSPKI = "HUTykbRGaoWR+vHTRk1OROpfBZLmwJZhjZ1Z8jO0Izo="
	flag := "--ignore-certificate-errors-spki-list=" + caSPKI
	if args := strings.Join(Build("/p", "http://127.0.0.1:1", caSPKI), "\n"); !strings.Contains(args, flag) {
		t.Fatalf("CA allowlist missing with proxy: %q", args)
	}
	if args := strings.Join(Build("/p", "", caSPKI), "\n"); strings.Contains(args, "--ignore-certificate-errors-spki-list=") {
		t.Fatalf("CA allowlist must be absent without a proxy: %q", args)
	}
}

func TestDeliberateExclusionsAndStealth(t *testing.T) {
	const caSPKI = "HUTykbRGaoWR+vHTRk1OROpfBZLmwJZhjZ1Z8jO0Izo="
	args := strings.Join(Build("/p", "http://127.0.0.1:1", caSPKI), "\n")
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
	plain := strings.Join(Build("/p", "", ""), "\n")
	if strings.Contains(plain, "--proxy-server=") || strings.Contains(plain, "--proxy-bypass-list") {
		t.Fatal("proxy flags must be absent without a proxy")
	}
}
