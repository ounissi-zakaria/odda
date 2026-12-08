package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/dynamic"
	"github.com/ounissi-zakaria/odda/internal/errs"
)

type testEnv struct {
	t        *testing.T
	m        *Manager
	drv      *fakeDriver
	proxy    *fakeProxy
	dataDir  string
	cfgHome  string
	displays []*fakeDisplay
}

func newEnv(t *testing.T, cfg config.Config, withProxy bool) *testEnv {
	t.Helper()
	env := &testEnv{
		t: t, drv: &fakeDriver{},
		dataDir: filepath.Join(t.TempDir(), ".odda"), cfgHome: filepath.Join(t.TempDir(), "config-home"),
	}
	var proxy ProxyLister
	if withProxy {
		env.proxy = &fakeProxy{}
		proxy = env.proxy
	}
	env.m = newManager(env.cfgHome, cfg, env.drv, proxy, env.dataDir)
	env.m.newDisplay = func() (displayHandle, error) {
		d := &fakeDisplay{}
		env.displays = append(env.displays, d)
		return d, nil
	}
	t.Cleanup(env.m.CloseAll)
	return env
}

func optStr(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

func (e *testEnv) open(t *testing.T, id string) map[string]any {
	t.Helper()
	r, err := e.m.OpenBrowser(optStr(id))
	if err != nil {
		t.Fatalf("OpenBrowser(%q): %v", id, err)
	}
	return r
}

func (e *testEnv) openErr(t *testing.T, id string) string {
	t.Helper()
	_, err := e.m.OpenBrowser(optStr(id))
	if err == nil {
		t.Fatalf("OpenBrowser(%q) unexpectedly succeeded", id)
	}
	be, ok := err.(*errs.BrowserOperationError)
	if !ok {
		t.Fatalf("OpenBrowser(%q) error type %T: %v", id, err, err)
	}
	return be.Msg
}

func (e *testEnv) instance(bid string) *instance {
	e.t.Helper()
	inst, err := e.m.requireInstance(bid)
	if err != nil {
		e.t.Fatal(err)
	}
	return inst
}

func (e *testEnv) page(bid string) *fakePage {
	e.t.Helper()
	inst := e.instance(bid)
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.tabs[1].(*fakePage)
}

func (e *testEnv) waitForCDP(inst *instance, tabID int) *fakeCDP {
	e.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		inst.mu.Lock()
		cdp := inst.cdpSessions[tabID]
		inst.mu.Unlock()
		if cdp != nil {
			return cdp.(*fakeCDP)
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("CDP session for tab %d never registered", tabID)
	return nil
}

func makeRecord(dataDir, id string) string {
	profile := dynamic.RecordProfileDir(dataDir, id)
	if err := os.MkdirAll(profile, 0o755); err != nil {
		panic(err)
	}
	return profile
}

// See ADR-0030.
func TestOpenBrowserMintsFreshTokensNeverReuses(t *testing.T) {
	env := newEnv(t, config.Defaults(), true)
	for _, taken := range []string{"aaaaa", "bbbbb", "ccccc"} {
		makeRecord(env.dataDir, taken)
	}
	seen := map[string]bool{"aaaaa": true, "bbbbb": true, "ccccc": true}
	var ids []string
	for range 3 {
		r := env.open(t, "")
		bid := r["browser_id"].(string)
		if !regexp.MustCompile(`^[a-z]{5}$`).MatchString(bid) || seen[bid] {
			t.Fatalf("token %q is not a fresh five-letter id", bid)
		}
		seen[bid] = true
		ids = append(ids, bid)
		if r["tab_id"] != 1 || r["status"] != "launched" || r["display"] != ":42" ||
			r["vnc_url"] != "vnc://127.0.0.1:5901" || r["novnc_url"] != "http://127.0.0.1:6080/vnc.html" {
			t.Fatalf("open result = %v", r)
		}
		if _, err := os.Stat(dynamic.RecordProfileDir(env.dataDir, bid)); err != nil {
			t.Fatalf("record profile missing: %v", err)
		}
		manifest, err := os.ReadFile(filepath.Join(dynamic.ExtensionDir(env.dataDir, bid), "manifest.json"))
		if err != nil || !strings.Contains(string(manifest), `"world": "MAIN"`) {
			t.Fatalf("userscript extension not synced at open: %v", err)
		}
	}
	if !reflectStrings(env.proxy.listened, ids) {
		t.Fatalf("proxy listeners = %v, want %v", env.proxy.listened, ids)
	}
	launch := env.drv.launches[0]
	profile := dynamic.RecordProfileDir(env.dataDir, ids[0])
	wantArgs := append([]string{}, launch.Args...)
	if wantArgs[len(wantArgs)-7] != "--user-data-dir="+profile || wantArgs[len(wantArgs)-6] != "--proxy-server=http://127.0.0.1:8001" || wantArgs[len(wantArgs)-5] != "--proxy-bypass-list=<-loopback>" || wantArgs[len(wantArgs)-4] != "--ignore-certificate-errors-spki-list="+fakeCASPKIHash || wantArgs[len(wantArgs)-3] != "--remote-debugging-pipe" || wantArgs[len(wantArgs)-2] != "--enable-unsafe-extension-debugging" || wantArgs[len(wantArgs)-1] != "about:blank" {
		t.Fatalf("launch args = %q", launch.Args)
	}
	if launch.UserDataDir != profile || launch.ProxyServer != "http://127.0.0.1:8001" || launch.ExecutablePath == "" {
		t.Fatalf("launch options = %+v", launch)
	}
	if launch.Env["DISPLAY"] != ":42" || launch.Env["XDG_SESSION_TYPE"] != "x11" || launch.Env["WAYLAND_DISPLAY"] != "" {
		t.Fatalf("launch env = %v", launch.Env)
	}
	rows := env.m.ListBrowsers()
	if len(rows) != 6 {
		t.Fatalf("rows = %v", rows)
	}
	byID := map[string]map[string]any{}
	for _, row := range rows {
		byID[row["browser_id"].(string)] = row
	}
	for _, id := range ids {
		row := byID[id]
		if row["state"] != "open" || row["tab_count"] != 1 || row["vnc_url"] != "vnc://127.0.0.1:5901" {
			t.Fatalf("open row = %v", row)
		}
	}
	for _, taken := range []string{"aaaaa", "bbbbb", "ccccc"} {
		if byID[taken]["state"] != "closed" || len(byID[taken]) != 2 {
			t.Fatalf("closed row = %v", byID[taken])
		}
	}
	sorted := true
	for i := 1; i < len(rows); i++ {
		sorted = sorted && rows[i-1]["browser_id"].(string) < rows[i]["browser_id"].(string)
	}
	if !sorted {
		t.Fatal("browser_list must be alphabetical")
	}
	if _, err := env.m.CloseBrowser(ids[0]); err != nil {
		t.Fatal(err)
	}
	if got := env.m.ListBrowsers(); byID[ids[0]]["state"] != "open" || findRow(got, ids[0])["state"] != "closed" {
		t.Fatalf("after close: %v", got)
	}
	if env.displays[0].closed != 1 || !env.drv.contexts[0].closed || !reflectStrings(env.proxy.unlistened, []string{"http://127.0.0.1:8001"}) {
		t.Fatalf("close must tear down display, context and listener: %+v %+v %v", env.displays[0], env.drv.contexts[0], env.proxy.unlistened)
	}
	if _, err := os.Stat(dynamic.RecordProfileDir(env.dataDir, ids[0])); err != nil {
		t.Fatal("close must keep the record")
	}
	r := env.open(t, ids[0])
	if r["browser_id"] != ids[0] || r["tab_id"] != 1 {
		t.Fatalf("reopen = %v", r)
	}
}

func strPtr(s string) *string { return &s }

func findRow(rows []map[string]any, id string) map[string]any {
	for _, row := range rows {
		if row["browser_id"] == id {
			return row
		}
	}
	return nil
}

func reflectStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// See ADR-0032.
func TestOpenBrowserErrors(t *testing.T) {
	env := newEnv(t, config.Config{MaxBrowsers: 2, VNCBind: "127.0.0.1"}, true)
	if got := env.openErr(t, "zzzzz"); got != "Browser zzzzz not found. Omit browser_id to open a fresh browser." {
		t.Fatalf("unknown id error = %q", got)
	}
	r := env.open(t, "")
	bid := r["browser_id"].(string)
	if got := env.openErr(t, bid); got != "Browser "+bid+" is already open." {
		t.Fatalf("already open = %q", got)
	}
	if got := env.openErr(t, strings.ToUpper(bid)); got != "Browser "+bid+" is already open." {
		t.Fatalf("already open (uppercase) = %q", got)
	}
	env.open(t, "")
	if got := env.openErr(t, ""); got != "Browser limit reached (2 open). Close a browser before opening another." {
		t.Fatalf("limit error = %q", got)
	}
	if _, err := env.m.CloseBrowser(bid); err != nil {
		t.Fatal(err)
	}
	makeRecord(env.dataDir, "qwert")
	lock := filepath.Join(dynamic.RecordProfileDir(env.dataDir, "qwert"), "SingletonLock")
	if err := os.Symlink(fmt.Sprintf("host-%d", os.Getpid()), lock); err != nil {
		t.Fatal(err)
	}
	if got := env.openErr(t, "qwert"); got != "Browser qwert is open in another session." {
		t.Fatalf("open elsewhere = %q", got)
	}
	if _, err := env.m.OpenBrowser(strPtr("QWERT")); err == nil || err.Error() != "Browser qwert is open in another session." {
		t.Fatalf("reopen must lower-case the id: %v", err)
	}

	env2 := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, true)
	env2.drv.launchErr = errors.New("node exploded")
	if got := env2.openErr(t, ""); got != "Failed to open browser: node exploded" {
		t.Fatalf("launch failure = %q", got)
	}
	if env2.displays[0].closed != 1 || !reflectStrings(env2.proxy.unlistened, []string{"http://127.0.0.1:8001"}) {
		t.Fatalf("failed launch must tear down display and listener: %+v %v", env2.displays[0], env2.proxy.unlistened)
	}
	if rows := env2.m.ListBrowsers(); len(rows) != 1 || rows[0]["state"] != "closed" {
		t.Fatalf("a failed launch leaves a closed record: %v", rows)
	}

	env3 := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, false)
	env3.drv.launchErr = errors.New("node exploded")
	if got := env3.openErr(t, ""); got != "Failed to open browser: node exploded" {
		t.Fatalf("launch failure without proxy = %q", got)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := FindChromeExecutable(); err == nil || err.Error() != "No Chrome or Chromium executable found on PATH" {
		t.Fatalf("FindChromeExecutable = %v", err)
	}
	env4 := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, true)
	if got := env4.openErr(t, ""); got != "Failed to open browser: No Chrome or Chromium executable found on PATH" {
		t.Fatalf("missing chrome = %q", got)
	}
	if len(env4.displays) != 0 || len(env4.proxy.listened) != 1 {
		t.Fatalf("missing chrome must not start a display: %v %v", env4.displays, env4.proxy.listened)
	}
	env4.proxy.listenErr = errors.New("no port")
	env4.drv.launchErr = nil
	t.Setenv("PATH", os.Getenv("PATH"))
	if got := env4.openErr(t, ""); got != "Failed to open browser: no port" {
		t.Fatalf("listen failure = %q", got)
	}
}

func TestOpenBrowserFailsWithoutCASPKIHash(t *testing.T) {
	env := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, true)
	env.proxy.noCA = true
	if got := env.openErr(t, ""); got != "Failed to open browser: proxy CA SPKI hash is empty" {
		t.Fatalf("empty CA hash error = %q", got)
	}
	if len(env.proxy.listened) != 0 || len(env.displays) != 0 {
		t.Fatalf("empty CA hash must fail before listening or starting a display: %v %v", env.proxy.listened, env.displays)
	}
}

// See ADR-0032.
func TestRecordOpenStateFromSingletonLock(t *testing.T) {
	env := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, false)
	dead := 0
	for p := 4194000; p > 4193000; p-- {
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", p)); errors.Is(err, os.ErrNotExist) {
			dead = p
			break
		}
	}
	stale := makeRecord(env.dataDir, "qwert")
	if err := os.Symlink(fmt.Sprintf("%s-%d", "host", dead), filepath.Join(stale, "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	live := makeRecord(env.dataDir, "plive")
	if err := os.Symlink(fmt.Sprintf("%s-%d", "host", os.Getpid()), filepath.Join(live, "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	makeRecord(env.dataDir, "noprf")
	if err := os.RemoveAll(filepath.Join(dynamic.BrowsersRoot(env.dataDir), "noprf", "profile")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dynamic.BrowsersRoot(env.dataDir), "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dynamic.BrowsersRoot(env.dataDir), "abcde", "userscripts-extension"), 0o755); err != nil {
		t.Fatal(err)
	}
	rows := env.m.ListBrowsers()
	if len(rows) != 2 || rows[0]["browser_id"] != "plive" || rows[0]["state"] != "open in another session" ||
		rows[1]["browser_id"] != "qwert" || rows[1]["state"] != "closed" {
		t.Fatalf("rows = %v", rows)
	}
	if got := env.openErr(t, "abcde"); got != "Browser abcde not found." {
		t.Fatalf("dir without profile is not a record: %q", got)
	}
	r := env.open(t, "qwert")
	if r["browser_id"] != "qwert" || r["status"] != "launched" {
		t.Fatalf("stale lock record must open: %v", r)
	}
	if env.drv.launches[0].UserDataDir != stale {
		t.Fatalf("reopen must reuse the record profile: %q", env.drv.launches[0].UserDataDir)
	}
	if _, err := env.m.Navigate("noprf", 1, "http://x", 0, "load"); err == nil || err.Error() != "Browser noprf not found." {
		t.Fatalf("navigate on a non-record: %v", err)
	}
	if _, err := env.m.Navigate("plive", 1, "http://x", 0, "load"); err == nil || err.Error() != "Browser plive is not open." {
		t.Fatalf("navigate on a closed record: %v", err)
	}
	if got := env.openErr(t, "plive"); got != "Browser plive is open in another session." {
		t.Fatalf("live lock = %q", got)
	}
	if _, err := env.m.Navigate("Qwert", 1, "http://x", 0, "load"); err != nil {
		t.Fatalf("ids are case-insensitive: %v", err)
	}
}

func TestSingletonLockPID(t *testing.T) {
	dir := t.TempDir()
	mk := func(target string) string {
		p := filepath.Join(dir, "SingletonLock")
		_ = os.Remove(p)
		_ = os.Symlink(target, p)
		return p
	}
	mk("host-1234")
	if pid, ok := singletonLockPID(dir); !ok || pid != 1234 {
		t.Fatalf("host-1234 → %d %v", pid, ok)
	}
	mk("-42")
	if pid, ok := singletonLockPID(dir); !ok || pid != 42 {
		t.Fatalf("-42 → %d %v", pid, ok)
	}
	for _, target := range []string{"1234", "host-", "host-12a"} {
		mk(target)
		if _, ok := singletonLockPID(dir); ok {
			t.Fatalf("%q must not parse", target)
		}
	}
	if _, ok := singletonLockPID(filepath.Join(dir, "missing")); ok {
		t.Fatal("missing lock must not parse")
	}
	if err := os.Remove(filepath.Join(dir, "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SingletonLock"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := singletonLockPID(filepath.Join(dir, "SingletonLock")); ok {
		t.Fatal("a regular file is not a lock")
	}
}

// See ADR-0032.
func TestBaseProfileSeedsCreationOnly(t *testing.T) {
	env := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, false)
	base := filepath.Join(env.cfgHome, "chrome-profile", "Default")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "seed-marker"), []byte("seeded"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := env.open(t, "")
	bid := r["browser_id"].(string)
	marker := filepath.Join(dynamic.RecordProfileDir(env.dataDir, bid), "Default", "seed-marker")
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "seeded" {
		t.Fatalf("seed marker not copied: %q %v", data, err)
	}
	if info, _ := os.Stat(marker); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode())
	}
	if _, err := env.m.CloseBrowser(bid); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	env.open(t, bid)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reopen must not re-seed the record")
	}
}

func TestSlimBaseProfile(t *testing.T) {
	base := t.TempDir()
	for _, p := range []string{"Crashpad/x", "Default/Cache/y", "Default/Code Cache", "Profile 1/GPUCache", "Default/Bookmarks", "Other/Cache"} {
		if err := os.MkdirAll(filepath.Join(base, filepath.FromSlash(p)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	slimBaseProfile(base)
	for _, gone := range []string{"Crashpad", "Default/Cache", "Default/Code Cache", "Profile 1/GPUCache"} {
		if _, err := os.Stat(filepath.Join(base, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived slimming", gone)
		}
	}
	for _, kept := range []string{"Default/Bookmarks", "Other/Cache"} {
		if _, err := os.Stat(filepath.Join(base, kept)); err != nil {
			t.Errorf("%s must survive slimming", kept)
		}
	}
	slimBaseProfile(filepath.Join(base, "missing"))
}

// See ADR-0040.
func TestTabLifecycleAndIdMonotonicity(t *testing.T) {
	env := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, true)
	bid := env.open(t, "")["browser_id"].(string)
	total := func(rows []map[string]any) int {
		n := 0
		for _, b := range rows {
			n += len(b["tabs"].([]map[string]any))
		}
		return n
	}
	rows, _ := env.m.ListTabs(nil)
	if total(rows) != 1 || rows[0]["browser_id"] != bid || len(rows[0]["tabs"].([]map[string]any)) != 1 {
		t.Fatalf("tabs_list = %v", rows)
	}
	r, err := env.m.OpenTab(bid, strPtr("http://x/"))
	if err != nil || r["tab_id"] != 2 || r["status"] != "opened" || r["browser_id"] != bid || len(r) != 3 {
		t.Fatalf("tabs_open = %v %v", r, err)
	}
	r, err = env.m.OpenTab(bid, strPtr(""))
	if err != nil || r["tab_id"] != 3 {
		t.Fatalf("tabs_open = %v %v", r, err)
	}
	if rows, _ = env.m.ListTabs(nil); total(rows) != 3 {
		t.Fatalf("tabs_list = %v", rows)
	}
	tabs := rows[0]["tabs"].([]map[string]any)
	if tabs[1]["tab_id"] != 2 || tabs[1]["url"] != "http://x/" || tabs[1]["title"] != "" {
		t.Fatalf("tab row = %v", tabs[1])
	}
	r, err = env.m.CloseTab(bid, 2)
	if err != nil || r["tab_id"] != 2 || r["status"] != "closed" || len(r) != 3 {
		t.Fatalf("tabs_close = %v %v", r, err)
	}
	if _, err := env.m.Eval(bid, 2, "1", 0); err == nil || err.Error() != "Tab 2 not found in browser "+bid+"." {
		t.Fatalf("closed tab eval = %v", err)
	}
	r, err = env.m.OpenTab(bid, strPtr("http://y/"))
	if err != nil || r["tab_id"] != 4 {
		t.Fatalf("tab ids must stay monotonic: %v %v", r, err)
	}
	for _, tab := range []int{1, 3} {
		if _, err := env.m.CloseTab(bid, tab); err != nil {
			t.Fatal(err)
		}
	}
	rows, _ = env.m.ListTabs(strPtr(bid))
	if len(rows[0]["tabs"].([]map[string]any)) != 1 {
		t.Fatalf("tabs_list = %v", rows)
	}
	r, err = env.m.CloseTab(bid, 4)
	if err != nil || r["browser_closed"] != true {
		t.Fatalf("closing the last tab closes the browser: %v %v", r, err)
	}
	if _, err := env.m.ListTabs(strPtr(bid)); err == nil || err.Error() != "Browser "+bid+" is not open." {
		t.Fatalf("tabs_list after close = %v", err)
	}
	if env.displays[0].closed != 1 {
		t.Fatalf("display = %+v", env.displays[0])
	}
}

func TestMultipleBrowsersIsolatedAndIdsNeverReused(t *testing.T) {
	env := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, true)
	r1 := env.open(t, "")
	if _, err := env.m.CloseBrowser(r1["browser_id"].(string)); err != nil {
		t.Fatal(err)
	}
	r2 := env.open(t, "")
	r3 := env.open(t, "")
	b2, b3 := r2["browser_id"].(string), r3["browser_id"].(string)
	if b2 == r1["browser_id"] || b3 == b2 || b3 == r1["browser_id"] || r2["tab_id"] != 1 || r3["tab_id"] != 1 {
		t.Fatalf("ids reused: %v %v %v", r1, r2, r3)
	}
	nav, err := env.m.Navigate(b2, 1, "http://site/", 0, "load")
	if err != nil || nav["status"] != "Navigated to: http://site/" {
		t.Fatalf("navigate = %v %v", nav, err)
	}
	rows, _ := env.m.ListTabs(nil)
	if len(rows) != 2 {
		t.Fatalf("tabs_list = %v", rows)
	}
	if v, err := env.m.Eval(b3, 1, "document.title", 0); err != nil || v != nil {
		t.Fatalf("eval b3 = %v %v", v, err)
	}
	for _, b := range []string{b3, b2} {
		if _, err := env.m.CloseBrowser(b); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.m.Navigate(b2, 1, "http://x", 0, "load"); err == nil || err.Error() != "Browser "+b2+" is not open." {
		t.Fatalf("navigate after close = %v", err)
	}
	if got := env.m.ListBrowsers(); len(got) != 3 {
		t.Fatalf("closed records must be listed: %v", got)
	}
}

func TestUnknownBrowserAndTabErrors(t *testing.T) {
	env := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, false)
	bid := env.open(t, "")["browser_id"].(string)
	for name, call := range map[string]func(string, int) error{
		"navigate":  func(b string, tab int) error { _, err := env.m.Navigate(b, tab, "http://x", 0, "load"); return err },
		"eval":      func(b string, tab int) error { _, err := env.m.Eval(b, tab, "1", 0); return err },
		"wait_for":  func(b string, tab int) error { _, err := env.m.WaitFor(b, tab, "1", time.Second); return err },
		"snapshot":  func(b string, tab int) error { _, err := env.m.PageSnapshot(b, tab, nil, false, false); return err },
		"find":      func(b string, tab int) error { _, err := env.m.PageFind(b, tab, "x", false); return err },
		"shot":      func(b string, tab int) error { _, _, err := env.m.Screenshot(b, tab, nil, false); return err },
		"click":     func(b string, tab int) error { _, err := env.m.PageClick(b, tab, "e1", time.Second); return err },
		"clickxy":   func(b string, tab int) error { _, err := env.m.PageClickCoords(b, tab, 1, 1); return err },
		"hoverxy":   func(b string, tab int) error { _, err := env.m.PageHoverCoords(b, tab, 1, 1); return err },
		"fill":      func(b string, tab int) error { _, err := env.m.PageFill(b, tab, "e1", "v", time.Second); return err },
		"hover":     func(b string, tab int) error { _, err := env.m.PageHover(b, tab, "e1", time.Second); return err },
		"upload":    func(b string, tab int) error { _, err := env.m.PageUpload(b, tab, "e1", nil, time.Second); return err },
		"listeners": func(b string, tab int) error { _, err := env.m.EventListeners(b, tab); return err },
		"covstart":  func(b string, tab int) error { _, err := env.m.CoverageStart(b, tab); return err },
		"covsnap": func(b string, tab int) error {
			_, err := env.m.CoverageSnapshot(b, tab, dynamic.CoverageOptions{})
			return err
		},
		"covstop": func(b string, tab int) error {
			_, err := env.m.CoverageStop(b, tab, dynamic.CoverageOptions{})
			return err
		},
		"wrapdump":  func(b string, tab int) error { _, err := env.m.WrapDump(b, tab, DumpOptions{}); return err },
		"wrapclear": func(b string, tab int) error { _, err := env.m.WrapClear(b, tab); return err },
		"lpadd": func(b string, tab int) error {
			_, err := env.m.LogpointAdd(b, tab, dynamic.LogpointAddOptions{URL: "x.js", Expr: "e"})
			return err
		},
		"lplist":   func(b string, tab int) error { _, err := env.m.LogpointList(b, tab); return err },
		"lpdump":   func(b string, tab int) error { _, err := env.m.LogpointDump(b, tab, DumpOptions{}); return err },
		"lpclear":  func(b string, tab int) error { _, err := env.m.LogpointClear(b, tab); return err },
		"lpremove": func(b string, tab int) error { _, err := env.m.LogpointRemove(b, tab, "lp-1"); return err },
		"scripts":  func(b string, tab int) error { _, err := env.m.ScriptsList(b, tab, "", false); return err },
		"ssearch": func(b string, tab int) error {
			_, err := env.m.ScriptSearch(b, tab, dynamic.ScriptSearchOptions{Query: "x", MaxMatches: 10})
			return err
		},
	} {
		if err := call("zzzzz", 1); err == nil || err.Error() != "Browser zzzzz not found." {
			t.Errorf("%s: unknown browser error = %v", name, err)
		}
		if err := call(bid, 9999); err == nil || err.Error() != fmt.Sprintf("Tab 9999 not found in browser %s.", bid) {
			t.Errorf("%s: unknown tab error = %v", name, err)
		}
	}
	for name, call := range map[string]func(string) error{
		"tabs_open":          func(b string) error { _, err := env.m.OpenTab(b, nil); return err },
		"tabs_close":         func(b string) error { _, err := env.m.CloseTab(b, 1); return err },
		"wrap_list":          func(b string) error { _, err := env.m.WrapList(b); return err },
		"wrap_remove":        func(b string) error { _, err := env.m.WrapRemove(b, "x"); return err },
		"wrap_add":           func(b string) error { _, err := env.m.WrapCallsAdd(b, "x", "y"); return err },
		"access_add":         func(b string) error { _, err := env.m.WrapAccessAdd(b, "x", "y"); return err },
		"userscript_install": func(b string) error { _, err := env.m.UserscriptInstall(b, "x", "1"); return err },
		"userscript_remove":  func(b string) error { _, err := env.m.UserscriptRemove(b, "x"); return err },
		"cookies_list":       func(b string) error { _, err := env.m.CookiesList(b, ""); return err },
		"cookies_clear":      func(b string) error { _, err := env.m.CookiesClear(b, nil, nil, nil); return err },
		"cookies_set":        func(b string) error { _, err := env.m.CookiesSet(b, nil); return err },
		"close":              func(b string) error { _, err := env.m.CloseBrowser(b); return err },
	} {
		if err := call("zzzzz"); err == nil || err.Error() != "Browser zzzzz not found." {
			t.Errorf("%s: unknown browser error = %v", name, err)
		}
	}
	if got := env.m.UserscriptList("zzzzz"); got == nil || len(got) != 0 {
		t.Fatalf("userscript_list on unknown browser = %v", got)
	}
	if _, err := env.m.HandleDialog(bid, 9999, "accept", nil); err == nil || err.Error() != fmt.Sprintf("Tab 9999 in browser %s has no open dialog.", bid) {
		t.Fatalf("dialog_handle on an unknown tab = %v", err)
	}
	if _, err := env.m.HandleDialog(bid, 1, "bogus", nil); err == nil || err.Error() != "Invalid dialog action 'bogus'; use 'accept' or 'dismiss'." {
		t.Fatalf("dialog_handle invalid action = %v", err)
	}
}

// See ADR-0063.
func TestStaleReaperClosesIdleBrowsersOnly(t *testing.T) {
	env := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, false)
	r := env.open(t, "")
	bid := r["browser_id"].(string)
	env.m.setStaleTimeout(120 * time.Millisecond)
	reaperDone := make(chan struct{})
	go func() {
		env.m.RunStaleReaper(context.Background())
		close(reaperDone)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if row := findRow(env.m.ListBrowsers(), bid); row["state"] == "closed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if row := findRow(env.m.ListBrowsers(), bid); row["state"] != "closed" {
		t.Fatalf("idle browser not reaped: %v", row)
	}
	env.m.CloseAll()
	select {
	case <-reaperDone:
	case <-time.After(2 * time.Second):
		t.Fatal("reaper must exit on CloseAll")
	}
	if env.displays[0].closed != 1 || !env.drv.contexts[0].closed {
		t.Fatalf("stale close must tear down: %+v %+v", env.displays[0], env.drv.contexts[0])
	}

	env2 := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, false)
	bid2 := env2.open(t, "")["browser_id"].(string)
	page2 := env2.page(bid2)
	release := make(chan struct{})
	page2.mu.Lock()
	page2.waitHook = func(fn string, timeout time.Duration) (any, error) { <-release; return "done", nil }
	page2.mu.Unlock()
	env2.m.setStaleTimeout(30 * time.Millisecond)
	go env2.m.RunStaleReaper(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	var got any
	go func() {
		defer wg.Done()
		got, _ = env2.m.WaitFor(bid2, 1, "window.x", 5*time.Second)
	}()
	time.Sleep(200 * time.Millisecond)
	if row := findRow(env2.m.ListBrowsers(), bid2); row["state"] != "open" {
		t.Fatalf("an in-flight call must protect the browser: %v", row)
	}
	close(release)
	wg.Wait()
	if got != "done" {
		t.Fatalf("wait_for = %v", got)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if row := findRow(env2.m.ListBrowsers(), bid2); row["state"] == "closed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if row := findRow(env2.m.ListBrowsers(), bid2); row["state"] != "closed" {
		t.Fatalf("browser must go stale once the call completes: %v", row)
	}
	env2.m.CloseAll()
}

func TestUpdateConfigTakesEffectLive(t *testing.T) {
	env := newEnv(t, config.Config{MaxBrowsers: 1, VNCBind: "127.0.0.1"}, false)
	bid := env.open(t, "")["browser_id"].(string)
	if _, err := env.m.OpenBrowser(nil); err == nil {
		t.Fatal("limit 1 allowed second open")
	}
	env.m.UpdateConfig(config.Config{MaxBrowsers: 2, VNCBind: "127.0.0.2"})
	bid2 := env.open(t, "")["browser_id"].(string)
	if env.m.OpenCount() != 2 || env.m.vncBind() != "127.0.0.2" {
		t.Fatalf("open=%d vncBind=%q", env.m.OpenCount(), env.m.vncBind())
	}
	reaperDone := make(chan struct{})
	go func() {
		env.m.RunStaleReaper(context.Background())
		close(reaperDone)
	}()
	time.Sleep(50 * time.Millisecond)
	if env.m.OpenCount() != 2 {
		t.Fatal("zero stale timeout reaped browsers")
	}
	env.m.setStaleTimeout(60 * time.Millisecond)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if env.m.OpenCount() == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if row1, row2 := findRow(env.m.ListBrowsers(), bid), findRow(env.m.ListBrowsers(), bid2); row1["state"] != "closed" || row2["state"] != "closed" {
		t.Fatalf("live stale timeout did not reap: %v %v", row1, row2)
	}
	bid3 := env.open(t, "")["browser_id"].(string)
	env.m.setStaleTimeout(0)
	time.Sleep(120 * time.Millisecond)
	if row := findRow(env.m.ListBrowsers(), bid3); row["state"] != "open" {
		t.Fatalf("N -> 0 did not disable reaping: %v", row)
	}
	env.m.setStaleTimeout(10 * time.Second)
	env.m.setStaleTimeout(50 * time.Millisecond)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if row := findRow(env.m.ListBrowsers(), bid3); row["state"] == "closed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if row := findRow(env.m.ListBrowsers(), bid3); row["state"] != "closed" {
		t.Fatalf("N -> M did not reschedule reap: %v", row)
	}
	env.m.CloseAll()
	select {
	case <-reaperDone:
	case <-time.After(2 * time.Second):
		t.Fatal("reaper did not exit")
	}
}

func TestNormalize(t *testing.T) {
	in := map[string]any{"a": float64(2), "b": []any{float64(1.5), float64(3)}, "c": "x", "d": float64(1e20)}
	want := map[string]any{"a": 2, "b": []any{1.5, 3}, "c": "x", "d": 1e20}
	got := normalize(in)
	if !reflectDeepEqual(got, want) {
		t.Fatalf("normalize = %#v", got)
	}
}

func reflectDeepEqual(a, b any) bool {
	return fmt.Sprintf("%v %T", a, a) == fmt.Sprintf("%v %T", b, b)
}
