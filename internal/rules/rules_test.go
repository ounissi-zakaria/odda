package rules

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/errs"
)

func driveT33(t *testing.T, h *session, id string) string {
	t.Helper()
	h.observe(storedFlow(t, h.dataDir, id, []byte(t33Body), "text/html", 200, "", ""))
	return id
}

func wantRules(t *testing.T, got map[string]any, key string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got[key], want) {
		t.Fatalf("%s: got %v, want %v", key, got[key], want)
	}
}

func TestDisableByNameSuppressesFutureOnlyAndEnableRestores(t *testing.T) {
	h := startSession(t)
	h.install("disclosure", fixture(t, "disclosure"))
	h.install("canary", canaryRule)
	before := driveT33(t, h, "t33-before")
	if h.finding(before, "user.ticket06-canary") == nil {
		t.Fatalf("canary finding missing on %s", before)
	}

	r := h.disable("name", "canary")
	wantRules(t, r, "rules", "user.ticket06-canary")
	if r["disabled"] != true || r["kind"] != "name" || r["value"] != "canary" {
		t.Fatalf("disable result %v", r)
	}

	after := driveT33(t, h, "t33-after")
	h.settle()
	if f := h.finding(after, "user.ticket06-canary"); f != nil {
		t.Fatalf("canary fired after disable: %v", f)
	}
	if h.finding(before, "user.ticket06-canary") == nil {
		t.Fatalf("past finding was removed")
	}
	if got := h.rulesFor("user.ticket06-canary"); !reflect.DeepEqual(got, []string{"project", "canary", "disabled", "medium"}) {
		t.Fatalf("row %v", got)
	}

	r = h.enable("name", "canary")
	wantRules(t, r, "rules", "user.ticket06-canary")
	if r["enabled"] != true {
		t.Fatalf("enable result %v", r)
	}
	back := driveT33(t, h, "t33-back")
	if h.finding(back, "user.ticket06-canary") == nil {
		t.Fatalf("canary not restored on %s", back)
	}
}

func TestDisableByIDTakesOneRuleOfASlot(t *testing.T) {
	h := startSession(t)
	h.install("disclosure", fixture(t, "disclosure"))
	h.install("pair", pairRule)

	wantRules(t, h.disable("id", "user.t33-a"), "rules", "user.t33-a")
	flow := driveT33(t, h, "t33-pair")
	h.settle()
	if h.finding(flow, "user.t33-a") != nil || h.finding(flow, "user.t33-b") == nil {
		t.Fatalf("unexpected findings: %v", h.ruleIDs(flow))
	}
	if got := h.rulesFor("user.t33-a"); got[2] != "disabled" {
		t.Fatalf("row %v", got)
	}
	if got := h.rulesFor("user.t33-b"); got[2] != "active" {
		t.Fatalf("row %v", got)
	}

	wantRules(t, h.enable("id", "user.t33-a"), "rules", "user.t33-a")
	again := driveT33(t, h, "t33-pair-back")
	if h.finding(again, "user.t33-a") == nil {
		t.Fatalf("t33-a not restored")
	}
}

func TestDisableAndEnableAreStrict(t *testing.T) {
	h := startSession(t)
	h.install("canary", canaryRule)
	disableErr := func(kind, value string) string {
		t.Helper()
		_, err := h.m.Disable(kind, value)
		if !errs.IsAnticipated(err) {
			t.Fatalf("disable %s %s: expected an error", kind, value)
		}
		return err.Error()
	}
	enableErr := func(kind, value string) string {
		t.Helper()
		_, err := h.m.Enable(kind, value)
		if !errs.IsAnticipated(err) {
			t.Fatalf("enable %s %s: expected an error", kind, value)
		}
		return err.Error()
	}
	for _, c := range []struct{ kind, value, want string }{
		{"name", "ghost", "No rule slot named 'ghost' is installed in either scope — see rule_list"},
		{"id", "user.ghost", "No rule with id 'user.ghost' is installed in either scope — see rule_list"},
	} {
		if got := disableErr(c.kind, c.value); got != c.want {
			t.Fatalf("got %q, want %q", got, c.want)
		}
	}
	h.disable("name", "canary")
	if got := disableErr("name", "canary"); got != "Rule slot 'canary' is already disabled" {
		t.Fatalf("got %q", got)
	}
	want := "Rule id 'user.ticket06-canary' is already disabled (slot 'canary' is disabled by name)"
	if got := disableErr("id", "user.ticket06-canary"); got != want {
		t.Fatalf("got %q", got)
	}
	if got := rowsJSON(t, h.m.List()); !strings.Contains(got, `"disabled_by":{"kind":"name","value":"canary"}`) {
		t.Fatalf("rows %s", got)
	}
	if got := enableErr("id", "user.ticket06-canary"); got != "Rule id 'user.ticket06-canary' is not disabled by id (slot 'canary' is disabled by name) — enable the slot with name='canary' to restore the rule" {
		t.Fatalf("got %q", got)
	}
	h.enable("name", "canary")
	h.disable("id", "user.ticket06-canary")
	if got := enableErr("name", "canary"); got != "Rule slot 'canary' is not disabled by name (rule 'user.ticket06-canary' is disabled by id) — enable that rule with id='user.ticket06-canary' to restore it" {
		t.Fatalf("got %q", got)
	}
	h.enable("id", "user.ticket06-canary")
	if got := enableErr("name", "canary"); got != "Rule slot 'canary' is not disabled" {
		t.Fatalf("got %q", got)
	}
}

func TestEnableReportsRulesKeptDownByTheOtherEntry(t *testing.T) {
	h := startSession(t)
	h.install("pair", `const RULES = [
    { id: "user.pair-a", severity: Severity.MEDIUM, title: "A", body_patterns: [String.raw`+"`odda-pair-a`"+`] },
    { id: "user.pair-b", severity: Severity.LOW, title: "B", body_patterns: [String.raw`+"`odda-pair-b`"+`] },
];`)
	h.disable("id", "user.pair-a")
	h.disable("name", "pair")
	r := h.enable("id", "user.pair-a")
	want := map[string]any{"enabled": true, "kind": "id", "value": "user.pair-a", "rules": []string{}, "still_disabled": []string{"user.pair-a"}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("enable result %v", r)
	}
	r = h.enable("name", "pair")
	wantRules(t, r, "rules", "user.pair-a", "user.pair-b")
	if !reflect.DeepEqual(r["still_disabled"], []string{}) {
		t.Fatalf("enable result %v", r)
	}
}

func placeGlobal(t *testing.T, cfgHome, name, source string) string {
	t.Helper()
	dir := filepath.Join(cfgHome, "rules", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RuleFilename), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fixture(t *testing.T, family string) string {
	t.Helper()
	src, _ := fixtureSource(t, family)
	return src
}

func TestRemovingAGlobalNameErrorsAndDisableCoversGlobals(t *testing.T) {
	h := startSession(t, func(_, cfgHome string) { placeGlobal(t, cfgHome, "curated", altRule) })
	h.install("disclosure", fixture(t, "disclosure"))
	_, err := h.m.Remove("curated", "project")
	if !errs.IsAnticipated(err) {
		t.Fatal("removing a global slot by its project name must fail")
	}
	for _, fragment := range []string{"Rule slot 'curated' is global", "rule_disable(name='curated')", "pass scope='global' to remove it"} {
		if !strings.Contains(err.Error(), fragment) {
			t.Fatalf("remove error %q lacks %q", err, fragment)
		}
	}
	if _, err := os.Stat(filepath.Join(h.cfgHome, "rules", "curated", RuleFilename)); err != nil {
		t.Fatalf("global slot file removed: %v", err)
	}

	before := driveT33(t, h, "t33-global-before")
	if h.finding(before, "user.ticket06-alt") == nil {
		t.Fatalf("global rule did not fire")
	}
	wantRules(t, h.disable("name", "curated"), "rules", "user.ticket06-alt")
	after := driveT33(t, h, "t33-global-after")
	h.settle()
	if h.finding(after, "user.ticket06-alt") != nil {
		t.Fatalf("global rule fired after disable")
	}
	if got := h.rulesFor("user.ticket06-alt"); !reflect.DeepEqual(got, []string{"global", "curated", "disabled", "low"}) {
		t.Fatalf("row %v", got)
	}
}

func TestRemoveClearsItsDisableEntriesReinstallStartsActive(t *testing.T) {
	h := startSession(t)
	h.install("disclosure", fixture(t, "disclosure"))
	h.install("byname", canaryRule)
	h.install("byid", altRule)
	h.disable("name", "byname")
	h.disable("id", "user.ticket06-alt")
	if got := listFiles(t, disabledDir(h)); len(got) != 2 {
		t.Fatalf("disable entries %v", got)
	}

	for _, name := range []string{"byname", "byid"} {
		r, err := h.m.Remove(name, "project")
		if err != nil {
			t.Fatal(err)
		}
		if r["removed"] != true || r["scope"] != "project" {
			t.Fatalf("remove result %v", r)
		}
	}
	if got := listFiles(t, disabledDir(h)); len(got) != 0 {
		t.Fatalf("disable entries left: %v", got)
	}

	res := h.install("byname", canaryRule)
	wantRules(t, res, "rules", "user.ticket06-canary")
	if got := h.rulesFor("user.ticket06-canary"); got[2] != "active" {
		t.Fatalf("row %v", got)
	}
	flow := driveT33(t, h, "t33-reinstall")
	if h.finding(flow, "user.ticket06-canary") == nil {
		t.Fatalf("reinstalled rule did not fire")
	}
}

func TestForceReinstallKeepsTheNameDisable(t *testing.T) {
	h := startSession(t)
	h.install("disclosure", fixture(t, "disclosure"))
	h.install("swap", canaryRule)
	h.disable("name", "swap")
	res, err := h.m.Install("swap", altRule, "", nil, "project", true)
	if err != nil {
		t.Fatal(err)
	}
	wantRules(t, res, "rules", "user.ticket06-alt")
	if got := h.rulesFor("user.ticket06-alt"); !reflect.DeepEqual(got, []string{"project", "swap", "disabled", "low"}) {
		t.Fatalf("row %v", got)
	}
	flow := driveT33(t, h, "t33-force")
	h.settle()
	if h.finding(flow, "user.ticket06-alt") != nil {
		t.Fatalf("alt fired under the kept name disable")
	}
	h.enable("name", "swap")
	back := driveT33(t, h, "t33-force-back")
	if h.finding(back, "user.ticket06-alt") == nil {
		t.Fatalf("alt not restored")
	}
}

func TestForceReinstallSameRuleIDReloadsTheLiveRule(t *testing.T) {
	h := startSession(t)
	h.install("disclosure", fixture(t, "disclosure"))
	h.install("canary", canaryRule)
	before := driveT33(t, h, "t33-reload-before")
	if f := h.finding(before, "user.ticket06-canary"); f == nil || f["title"] != "Ticket06 canary marker disclosed" || f["severity"] != "medium" {
		t.Fatalf("v1 finding %v", f)
	}
	if _, err := h.m.Install("canary", canaryV2Rule, "", nil, "project", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.Install("canary", canaryV2Rule, "", nil, "project", false); err == nil || err.Error() != "Rule slot 'canary' already installed. Use force to overwrite." {
		t.Fatalf("install without force: %v", err)
	}
	after := driveT33(t, h, "t33-reload-after")
	f := h.finding(after, "user.ticket06-canary")
	if f == nil || f["title"] != "Ticket06 canary v2" || f["severity"] != "high" {
		t.Fatalf("v2 finding %v", f)
	}
	if len(h.ruleIDs(after)) != 2 {
		t.Fatalf("stale rule still firing: %v", h.ruleIDs(after))
	}
}

func TestDisablesPersistAcrossBoots(t *testing.T) {
	dataDir, cfgHome := t.TempDir(), t.TempDir()
	first := bootSession(t, dataDir, cfgHome, nil)
	first.install("canary", canaryRule)
	first.disable("id", "user.ticket06-canary")
	first.cancel()
	<-first.done
	first.m.Close()

	h := bootSession(t, dataDir, cfgHome, nil)
	h.install("disclosure", fixture(t, "disclosure"))
	if got := h.rulesFor("user.ticket06-canary"); got[2] != "disabled" || got[1] != "canary" {
		t.Fatalf("row after boot %v", got)
	}
	flow := driveT33(t, h, "t33-boot")
	h.settle()
	if h.finding(flow, "user.ticket06-canary") != nil {
		t.Fatalf("disabled rule fired after boot")
	}
	wantRules(t, h.enable("id", "user.ticket06-canary"), "rules", "user.ticket06-canary")
	back := driveT33(t, h, "t33-boot-back")
	if h.finding(back, "user.ticket06-canary") == nil {
		t.Fatalf("rule not restored after boot")
	}
}

func TestStaleDisableEntryRendersTargetMissingAndClears(t *testing.T) {
	dataDir, cfgHome := t.TempDir(), t.TempDir()
	first := bootSession(t, dataDir, cfgHome, func(_, cfgHome string) { placeGlobal(t, cfgHome, "gone", canaryRule) })
	first.disable("name", "gone")
	first.cancel()
	<-first.done
	first.m.Close()
	if err := os.RemoveAll(filepath.Join(cfgHome, "rules", "gone")); err != nil {
		t.Fatal(err)
	}

	h := bootSession(t, dataDir, cfgHome, nil)
	want := `[{"error":"disable entry matches no installed rule","id":null,"scope":null,"severity":null,"slot":"gone","state":"disabled"}]`
	if got := rowsJSON(t, h.m.List()); got != want {
		t.Fatalf("rows %s", got)
	}
	r := h.enable("name", "gone")
	if !reflect.DeepEqual(r, map[string]any{"enabled": true, "kind": "name", "value": "gone", "rules": []string{}, "still_disabled": []string{}}) {
		t.Fatalf("enable result %v", r)
	}
	if rows := h.m.List(); len(rows) != 0 {
		t.Fatalf("rows left: %v", rows)
	}
}

func TestCrossScopeIDCollisionRejectedAtInstall(t *testing.T) {
	h := startSession(t, func(_, cfgHome string) { placeGlobal(t, cfgHome, "curated", altRule) })
	_, err := h.m.Install("clash", altRule, "", nil, "project", false)
	if err == nil {
		t.Fatal("cross-scope collision accepted")
	}
	for _, fragment := range []string{
		"Rule id 'user.ticket06-alt' is already registered by rule slot 'curated' in the global rules dir",
		"unique across both scopes",
	} {
		if !strings.Contains(err.Error(), fragment) {
			t.Fatalf("collision error %q lacks %q", err, fragment)
		}
	}
	if strings.Contains(err.Error(), "A rule file must look like") {
		t.Fatalf("collision error must not carry the skeleton: %q", err)
	}
	if _, err := os.Stat(filepath.Join(h.dataDir, "rules", "clash")); !os.IsNotExist(err) {
		t.Fatalf("clash slot written: %v", err)
	}
	if _, err := h.m.Install("twice", `const RULES = [{id: "user.dup", severity: Severity.LOW, title: "a"}, {id: "user.dup", severity: Severity.LOW, title: "b"}];`, "", nil, "project", false); err == nil || err.Error() != "Rule id 'user.dup' is defined twice in rule slot 'twice'; rule ids must be unique" {
		t.Fatalf("duplicate-in-slot error: %v", err)
	}
	if _, err := h.m.Install("twin", altRule, "", nil, "global", true); err == nil || err.Error() != "Rule id 'user.ticket06-alt' is already registered by rule slot 'curated' in the global rules dir; rule ids are unique across both scopes — choose a different id" {
		t.Fatalf("global collision error: %v", err)
	}
	h.install("first", canaryRule)
	if _, err := h.m.Install("second", canaryRule, "", nil, "project", true); err == nil || err.Error() != "Rule id 'user.ticket06-canary' is already registered by rule slot 'first'; remove that slot or choose a different id" {
		t.Fatalf("project collision error: %v", err)
	}
}

func TestNameDisableCoversBothScopesTwinNames(t *testing.T) {
	h := startSession(t, func(_, cfgHome string) { placeGlobal(t, cfgHome, "twin", altRule) })
	h.install("disclosure", fixture(t, "disclosure"))
	h.install("twin", canaryRule)
	wantRules(t, h.disable("name", "twin"), "rules", "user.ticket06-canary", "user.ticket06-alt")
	if got := h.rulesFor("user.ticket06-canary"); got[2] != "disabled" {
		t.Fatalf("project row %v", got)
	}
	if got := h.rulesFor("user.ticket06-alt"); !reflect.DeepEqual(got, []string{"global", "twin", "disabled", "low"}) {
		t.Fatalf("global row %v", got)
	}
	flow := driveT33(t, h, "t33-twin")
	h.settle()
	if ids := h.ruleIDs(flow); !reflect.DeepEqual(ids, []string{"disclosure.stack-trace"}) {
		t.Fatalf("findings %v", ids)
	}
	h.enable("name", "twin")
	back := driveT33(t, h, "t33-twin-back")
	ids := h.ruleIDs(back)
	if len(ids) != 3 {
		t.Fatalf("findings after enable %v", ids)
	}
}

func TestGlobalScopeInstallAndRemove(t *testing.T) {
	h := startSession(t)
	h.install("disclosure", fixture(t, "disclosure"))
	res, err := h.m.Install("shared", altRule, "", nil, "global", false)
	if err != nil {
		t.Fatal(err)
	}
	if res["scope"] != "global" || res["name"] != "shared" {
		t.Fatalf("install result %v", res)
	}
	if _, err := os.Stat(filepath.Join(h.cfgHome, "rules", "shared", RuleFilename)); err != nil {
		t.Fatalf("global slot file: %v", err)
	}
	if got := h.rulesFor("user.ticket06-alt"); got[0] != "global" || got[2] != "active" {
		t.Fatalf("row %v", got)
	}
	flow := driveT33(t, h, "t33-tool-global")
	if h.finding(flow, "user.ticket06-alt") == nil {
		t.Fatalf("global rule did not fire")
	}

	r, err := h.m.Remove("shared", "global")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"name": "shared", "scope": "global", "removed": true, "rules": []string{"user.ticket06-alt"}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("remove result %v", r)
	}
	if _, err := os.Stat(filepath.Join(h.cfgHome, "rules", "shared")); !os.IsNotExist(err) {
		t.Fatalf("global slot dir left: %v", err)
	}
	if h.rulesFor("user.ticket06-alt") != nil {
		t.Fatalf("row left after remove")
	}
	if h.finding(flow, "user.ticket06-alt") == nil {
		t.Fatalf("past finding removed")
	}
	after := driveT33(t, h, "t33-tool-global-after")
	h.settle()
	if h.finding(after, "user.ticket06-alt") != nil {
		t.Fatalf("removed rule still fires")
	}
	if _, err := h.m.Remove("shared", "global"); !errs.IsAnticipated(err) || err.Error() != "Rule slot 'shared' not found in the global rules dir — see rule_list" {
		t.Fatalf("remove error: %v", err)
	}
	if _, err := h.m.Remove("nother", "project"); !errs.IsAnticipated(err) || err.Error() != "Rule slot 'nother' not found in the project rules dir — see rule_list" {
		t.Fatalf("remove error: %v", err)
	}
}

func TestInstallCopiesListedAssetsOnly(t *testing.T) {
	h := startSession(t)
	src, path := fixtureSource(t, "retirejs")
	res, err := h.m.Install("retirejs", src, path, []string{"jsrepository.json", "jsrepository.LICENSE"}, "project", false)
	if err != nil {
		t.Fatal(err)
	}
	wantRules(t, res, "assets", "jsrepository.json", "jsrepository.LICENSE")
	got := listFiles(t, filepath.Join(h.dataDir, "rules", "retirejs"))
	if !reflect.DeepEqual(got, []string{"jsrepository.LICENSE", "jsrepository.json", RuleFilename}) {
		t.Fatalf("slot dir %v", got)
	}
	if res["size"] != int64(len(src)) {
		t.Fatalf("size %v", res["size"])
	}
	_ = path
	flow := storedFlow(t, h.dataDir, "t05", readFixture(t, "ticket05-jquery-old.js"), "application/javascript", 200, "", "")
	if f := h.observe(flow); len(f) != 1 || f[0]["rule_id"] != "js.outdated-library" {
		t.Fatalf("retirejs findings %v", f)
	}
}

func TestInstallSourceOnlyRetirejsFailsFastWithoutDataset(t *testing.T) {
	h := startSession(t)
	src, _ := fixtureSource(t, "retirejs")
	err := h.installErr("retirejs", src)
	for _, fragment := range []string{"Failed to load rule slot 'retirejs'", "FileNotFoundError", "jsrepository.json", "A rule file must look like:"} {
		if !strings.Contains(err, fragment) {
			t.Fatalf("error %q lacks %q", err, fragment)
		}
	}
	if h.m.NameExists("retirejs", "project") {
		t.Fatalf("failed install left a slot behind")
	}
}

func TestSlotNameCannotEscapeTheRulesDir(t *testing.T) {
	h := startSession(t)
	for _, name := range []string{"../evil", "a/b", "", ".", ".."} {
		if err := h.installErr(name, canaryRule); !strings.Contains(err, "Invalid rule slot name") {
			t.Fatalf("%q: %q", name, err)
		}
		if _, err := h.m.Remove(name, "project"); err == nil {
			t.Fatalf("remove %q accepted", name)
		}
	}
}
