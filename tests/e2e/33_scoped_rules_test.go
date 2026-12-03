package e2e

// See ADR-0044.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

var t33Body = "<html><body>ticket33 page; Traceback (most recent call last): " +
	"File \"/app/t33.py\"; canary " + t06Canary + " present</body></html>\n"

const ruleCanaryV2 = `const RULES = [
    {
        id: "user.ticket06-canary",
        severity: Severity.HIGH,
        title: "Ticket06 canary v2",
        body_patterns: ["odda-ticket06-canary"],
    },
];`

const rulePair = `const RULES = [
    {
        id: "user.t33-a",
        severity: Severity.LOW,
        title: "Ticket33 pair member a",
        body_patterns: ["odda-ticket06-canary"],
    },
    {
        id: "user.t33-b",
        severity: Severity.LOW,
        title: "Ticket33 pair member b",
        body_patterns: ["odda-ticket06-canary"],
    },
];`

func placeGlobal(t *testing.T, cfgHome, name, source string) {
	t.Helper()
	slot := filepath.Join(cfgHome, "rules", name)
	if err := os.MkdirAll(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(slot, "rule.js"), source)
}

func scopedSite(t *testing.T) *e2efix.Server {
	t.Helper()
	return e2efix.FixtureSite(t, nil, t33Body)
}

func assertNoFinding(t *testing.T, h *Harness, flowID, ruleID string) {
	t.Helper()
	waitRuleFinding(t, h, flowID, "disclosure.stack-trace")
	for _, f := range h.FindingsFor(flowID) {
		if f["rule_id"] == ruleID {
			t.Fatalf("unexpected %q finding for flow %q: %v", ruleID, flowID, f)
		}
	}
}

type ruleKey struct{ scope, id string }

func ruleRows(t *testing.T, h *Harness) map[ruleKey]map[string]any {
	t.Helper()
	out := map[ruleKey]map[string]any{}
	for _, row := range asList(h.Call("rule_list", map[string]any{})) {
		r := asMap(row)
		out[ruleKey{asStr(r["scope"]), asStr(r["id"])}] = r
	}
	return out
}

func TestDisableByNameSuppressesFutureOnlyAndEnableRestores(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := scopedSite(t)
	h.SeedSlot("disclosure")
	h.Call("rule_install", map[string]any{"name": "canary", "source": ruleCanary})
	before := drive(t, h, fx, "t33-before")
	waitRuleFinding(t, h, asStr(before["id"]), "user.ticket06-canary")

	r := h.Call("rule_disable", map[string]any{"name": "canary"})
	want := map[string]any{"disabled": true, "kind": "name", "value": "canary", "rules": []any{"user.ticket06-canary"}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("disable %v", r)
	}

	after := drive(t, h, fx, "t33-after")
	assertNoFinding(t, h, asStr(after["id"]), "user.ticket06-canary")
	if waitRuleFinding(t, h, asStr(before["id"]), "user.ticket06-canary") == nil {
		t.Fatal("past finding was removed")
	}

	if row := ruleRows(t, h)[ruleKey{"project", "user.ticket06-canary"}]; row["state"] != "disabled" || !reflect.DeepEqual(row["disabled_by"], map[string]any{"kind": "name", "value": "canary"}) {
		t.Fatalf("row %v", row)
	}

	r = h.Call("rule_enable", map[string]any{"name": "canary"})
	want = map[string]any{"enabled": true, "kind": "name", "value": "canary", "rules": []any{"user.ticket06-canary"}, "still_disabled": []any{}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("enable %v", r)
	}
	back := drive(t, h, fx, "t33-back")
	waitRuleFinding(t, h, asStr(back["id"]), "user.ticket06-canary")
}

func TestDisableByIDTakesOneRuleOfASlot(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := scopedSite(t)
	h.SeedSlot("disclosure")
	h.Call("rule_install", map[string]any{"name": "pair", "source": rulePair})

	r := asMap(h.Call("rule_disable", map[string]any{"id": "user.t33-a"}))
	if !reflect.DeepEqual(asList(r["rules"]), []any{"user.t33-a"}) {
		t.Fatalf("disable %v", r)
	}

	flow := drive(t, h, fx, "t33-pair")
	waitRuleFinding(t, h, asStr(flow["id"]), "user.t33-b")
	assertNoFinding(t, h, asStr(flow["id"]), "user.t33-a")

	rows := ruleRows(t, h)
	if rows[ruleKey{"project", "user.t33-a"}]["state"] != "disabled" || rows[ruleKey{"project", "user.t33-b"}]["state"] != "active" {
		t.Fatalf("rows %v", rows)
	}
	if !reflect.DeepEqual(rows[ruleKey{"project", "user.t33-a"}]["disabled_by"], map[string]any{"kind": "id", "value": "user.t33-a"}) {
		t.Fatalf("rows %v", rows)
	}
	if err := h.CallErr("rule_enable", map[string]any{"name": "pair"}); err != "Rule slot 'pair' is not disabled by name (rule 'user.t33-a' is disabled by id) — enable that rule with id='user.t33-a' to restore it" {
		t.Fatalf("error %q", err)
	}

	r = asMap(h.Call("rule_enable", map[string]any{"id": "user.t33-a"}))
	if !reflect.DeepEqual(asList(r["rules"]), []any{"user.t33-a"}) {
		t.Fatalf("enable %v", r)
	}
	again := drive(t, h, fx, "t33-pair-back")
	waitRuleFinding(t, h, asStr(again["id"]), "user.t33-a")
}

func TestDisableAndEnableAreStrictEverywhere(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.Call("rule_install", map[string]any{"name": "canary", "source": ruleCanary})

	if err := h.CallErr("rule_disable", map[string]any{}); err != "Pass exactly one of name or id" {
		t.Fatalf("error %q", err)
	}
	if err := h.CallErr("rule_disable", map[string]any{"name": "canary", "id": "user.ticket06-canary"}); err != "Pass exactly one of name or id" {
		t.Fatalf("error %q", err)
	}

	if err := h.CallErr("rule_disable", map[string]any{"name": "ghost"}); !strings.Contains(err, "No rule slot named 'ghost' is installed in either scope") {
		t.Fatalf("error %q", err)
	}
	if err := h.CallErr("rule_disable", map[string]any{"id": "user.ghost"}); !strings.Contains(err, "No rule with id 'user.ghost' is installed in either scope") {
		t.Fatalf("error %q", err)
	}

	h.Call("rule_disable", map[string]any{"name": "canary"})
	if err := h.CallErr("rule_disable", map[string]any{"name": "canary"}); !strings.Contains(err, "Rule slot 'canary' is already disabled") {
		t.Fatalf("error %q", err)
	}
	if err := h.CallErr("rule_disable", map[string]any{"id": "user.ticket06-canary"}); err != "Rule id 'user.ticket06-canary' is already disabled (slot 'canary' is disabled by name)" {
		t.Fatalf("error %q", err)
	}
	if err := h.CallErr("rule_enable", map[string]any{"id": "user.ticket06-canary"}); err != "Rule id 'user.ticket06-canary' is not disabled by id (slot 'canary' is disabled by name) — enable the slot with name='canary' to restore the rule" {
		t.Fatalf("error %q", err)
	}

	h.Call("rule_enable", map[string]any{"name": "canary"})
	if err := h.CallErr("rule_enable", map[string]any{"name": "canary"}); err != "Rule slot 'canary' is not disabled" {
		t.Fatalf("error %q", err)
	}
}

func TestRemovingAGlobalNameErrorsAndDisableCoversGlobals(t *testing.T) {
	t.Parallel()
	cfgHome := e2efix.TempConfigHome(t)
	placeGlobal(t, cfgHome, "curated", ruleAlt)
	h := StartOn(t, t.TempDir(), cfgHome)
	fx := scopedSite(t)
	h.SeedSlot("disclosure")
	err := h.CallErr("rule_remove", map[string]any{"name": "curated"})
	for _, want := range []string{"Rule slot 'curated' is global", "rule_disable(name='curated')", "pass scope='global' to remove it"} {
		if !strings.Contains(err, want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
	if !fileExists(filepath.Join(cfgHome, "rules", "curated", "rule.js")) {
		t.Fatal("global slot removed")
	}

	before := drive(t, h, fx, "t33-global-before")
	waitRuleFinding(t, h, asStr(before["id"]), "user.ticket06-alt")

	r := asMap(h.Call("rule_disable", map[string]any{"name": "curated"}))
	if !reflect.DeepEqual(asList(r["rules"]), []any{"user.ticket06-alt"}) {
		t.Fatalf("disable %v", r)
	}
	after := drive(t, h, fx, "t33-global-after")
	assertNoFinding(t, h, asStr(after["id"]), "user.ticket06-alt")

	row := ruleRows(t, h)[ruleKey{"global", "user.ticket06-alt"}]
	if row["slot"] != "curated" || row["state"] != "disabled" {
		t.Fatalf("row %v", row)
	}
}

func TestRemoveClearsItsDisableEntriesReinstallStartsActive(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := scopedSite(t)
	h.SeedSlot("disclosure")
	h.Call("rule_install", map[string]any{"name": "byname", "source": ruleCanary})
	h.Call("rule_install", map[string]any{"name": "byid", "source": ruleAlt})
	h.Call("rule_disable", map[string]any{"name": "byname"})
	h.Call("rule_disable", map[string]any{"id": "user.ticket06-alt"})
	disabledDir := filepath.Join(h.DataDir, "scanner", "disabled")
	if !hasEntries(t, disabledDir) {
		t.Fatal("disable entries not written")
	}

	h.Call("rule_remove", map[string]any{"name": "byname"})
	h.Call("rule_remove", map[string]any{"name": "byid"})
	if hasEntries(t, disabledDir) {
		t.Fatal("disable entries survived their slots")
	}

	h.Call("rule_install", map[string]any{"name": "byname", "source": ruleCanary})
	if row := ruleRows(t, h)[ruleKey{"project", "user.ticket06-canary"}]; row["state"] != "active" {
		t.Fatalf("row %v", row)
	}
	flow := drive(t, h, fx, "t33-reinstall")
	waitRuleFinding(t, h, asStr(flow["id"]), "user.ticket06-canary")
}

func hasEntries(t *testing.T, dir string) bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return false
		}
		t.Fatal(err)
	}
	return len(entries) > 0
}

func TestForceReinstallKeepsTheNameDisable(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := scopedSite(t)
	h.SeedSlot("disclosure")
	h.Call("rule_install", map[string]any{"name": "swap", "source": ruleCanary})
	h.Call("rule_disable", map[string]any{"name": "swap"})
	h.Call("rule_install", map[string]any{"name": "swap", "source": ruleAlt, "force": true})

	if row := ruleRows(t, h)[ruleKey{"project", "user.ticket06-alt"}]; row["state"] != "disabled" {
		t.Fatalf("row %v", row)
	}
	flow := drive(t, h, fx, "t33-force")
	assertNoFinding(t, h, asStr(flow["id"]), "user.ticket06-alt")

	h.Call("rule_enable", map[string]any{"name": "swap"})
	back := drive(t, h, fx, "t33-force-back")
	waitRuleFinding(t, h, asStr(back["id"]), "user.ticket06-alt")
}

func TestForceReinstallSameRuleIDReloadsTheLiveRule(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := scopedSite(t)
	h.SeedSlot("disclosure")
	h.Call("rule_install", map[string]any{"name": "canary", "source": ruleCanary})
	before := drive(t, h, fx, "t33-reload-before")
	if finding := waitRuleFinding(t, h, asStr(before["id"]), "user.ticket06-canary"); finding["title"] != "Ticket06 canary marker disclosed" {
		t.Fatalf("finding %v", finding)
	}

	h.Call("rule_install", map[string]any{"name": "canary", "source": ruleCanaryV2, "force": true})

	after := drive(t, h, fx, "t33-reload-after")
	finding := waitRuleFinding(t, h, asStr(after["id"]), "user.ticket06-canary")
	if finding["title"] != "Ticket06 canary v2" || finding["severity"] != "high" {
		t.Fatalf("finding %v", finding)
	}
}

func TestDisablesPersistAcrossBoots(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	cfgHome := e2efix.TempConfigHome(t)
	first := StartOn(t, dataDir, cfgHome)
	first.Call("rule_install", map[string]any{"name": "canary", "source": ruleCanary})
	first.Call("rule_disable", map[string]any{"id": "user.ticket06-canary"})
	first.Shutdown()

	h := StartOn(t, dataDir, cfgHome)
	fx := scopedSite(t)
	h.SeedSlot("disclosure")
	if row := ruleRows(t, h)[ruleKey{"project", "user.ticket06-canary"}]; row["state"] != "disabled" {
		t.Fatalf("row %v", row)
	}
	flow := drive(t, h, fx, "t33-boot")
	assertNoFinding(t, h, asStr(flow["id"]), "user.ticket06-canary")

	h.Call("rule_enable", map[string]any{"id": "user.ticket06-canary"})
	back := drive(t, h, fx, "t33-boot-back")
	waitRuleFinding(t, h, asStr(back["id"]), "user.ticket06-canary")
}

func TestStaleDisableEntryRendersTargetMissingAndClears(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	cfgHome := e2efix.TempConfigHome(t)
	placeGlobal(t, cfgHome, "gone", ruleCanary)
	first := StartOn(t, dataDir, cfgHome)
	first.Call("rule_disable", map[string]any{"name": "gone"})
	first.Shutdown()

	if err := os.RemoveAll(filepath.Join(cfgHome, "rules", "gone")); err != nil {
		t.Fatal(err)
	}
	h := StartOn(t, dataDir, cfgHome)
	want := []any{map[string]any{"slot": "gone", "id": nil, "severity": nil, "scope": nil, "state": "disabled", "error": "disable entry matches no installed rule"}}
	if rows := asList(h.Call("rule_list", map[string]any{})); !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows %v", rows)
	}
	r := h.Call("rule_enable", map[string]any{"name": "gone"})
	if !reflect.DeepEqual(r, map[string]any{"enabled": true, "kind": "name", "value": "gone", "rules": []any{}, "still_disabled": []any{}}) {
		t.Fatalf("enable %v", r)
	}
	if rows := asList(h.Call("rule_list", map[string]any{})); len(rows) != 0 {
		t.Fatalf("rows left: %v", rows)
	}
}

func TestCrossScopeIDCollisionRejectedAtInstall(t *testing.T) {
	t.Parallel()
	cfgHome := e2efix.TempConfigHome(t)
	placeGlobal(t, cfgHome, "curated", ruleAlt)
	h := StartOn(t, t.TempDir(), cfgHome)
	err := h.CallErr("rule_install", map[string]any{"name": "clash", "source": ruleAlt})
	for _, want := range []string{
		"Rule id 'user.ticket06-alt' is already registered by rule slot 'curated' in the global rules dir",
		"unique across both scopes",
	} {
		if !strings.Contains(err, want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
	if fileExists(filepath.Join(h.DataDir, "rules", "clash")) {
		t.Fatal("colliding slot reached disk")
	}
}

func TestNameDisableCoversBothScopesTwinNames(t *testing.T) {
	t.Parallel()
	cfgHome := e2efix.TempConfigHome(t)
	placeGlobal(t, cfgHome, "twin", ruleAlt)
	h := StartOn(t, t.TempDir(), cfgHome)
	fx := scopedSite(t)
	h.SeedSlot("disclosure")
	h.Call("rule_install", map[string]any{"name": "twin", "source": ruleCanary})

	r := asMap(h.Call("rule_disable", map[string]any{"name": "twin"}))
	if !reflect.DeepEqual(asList(r["rules"]), []any{"user.ticket06-canary", "user.ticket06-alt"}) {
		t.Fatalf("disable %v", r)
	}

	rows := ruleRows(t, h)
	if rows[ruleKey{"project", "user.ticket06-canary"}]["state"] != "disabled" || rows[ruleKey{"global", "user.ticket06-alt"}]["state"] != "disabled" {
		t.Fatalf("rows %v", rows)
	}

	flow := drive(t, h, fx, "t33-twin")
	assertNoFinding(t, h, asStr(flow["id"]), "user.ticket06-canary")
	assertNoFinding(t, h, asStr(flow["id"]), "user.ticket06-alt")

	h.Call("rule_enable", map[string]any{"name": "twin"})
	back := drive(t, h, fx, "t33-twin-back")
	waitRuleFinding(t, h, asStr(back["id"]), "user.ticket06-canary")
	waitRuleFinding(t, h, asStr(back["id"]), "user.ticket06-alt")
}

func TestGlobalScopeInstallAndRemoveViaTools(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := scopedSite(t)
	h.SeedSlot("disclosure")
	r := asMap(h.Call("rule_install", map[string]any{"name": "shared", "source": ruleAlt, "scope": "global"}))
	if r["scope"] != "global" {
		t.Fatalf("install %v", r)
	}
	if !fileExists(filepath.Join(h.CfgHome, "rules", "shared", "rule.js")) {
		t.Fatal("global slot not written")
	}

	if row := ruleRows(t, h)[ruleKey{"global", "user.ticket06-alt"}]; row["state"] != "active" {
		t.Fatalf("row %v", row)
	}

	flow := drive(t, h, fx, "t33-tool-global")
	waitRuleFinding(t, h, asStr(flow["id"]), "user.ticket06-alt")

	r = asMap(h.Call("rule_remove", map[string]any{"name": "shared", "scope": "global"}))
	want := map[string]any{"name": "shared", "scope": "global", "removed": true, "rules": []any{"user.ticket06-alt"}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("remove %v", r)
	}
	if fileExists(filepath.Join(h.CfgHome, "rules", "shared")) {
		t.Fatal("global slot left behind")
	}
	if _, ok := ruleRows(t, h)[ruleKey{"global", "user.ticket06-alt"}]; ok {
		t.Fatal("removed rule still listed")
	}
	if waitRuleFinding(t, h, asStr(flow["id"]), "user.ticket06-alt") == nil {
		t.Fatal("past finding was removed")
	}

	after := drive(t, h, fx, "t33-tool-global-after")
	assertNoFinding(t, h, asStr(after["id"]), "user.ticket06-alt")
}

func TestRuleScopeParameterShape(t *testing.T) {
	t.Parallel()
	h := Start(t)
	if err := h.CallErr("rule_install", map[string]any{"name": "x", "source": ruleCanary, "scope": "world"}); err != "scope must be one of project, global" {
		t.Fatalf("error %q", err)
	}
	if err := h.CallErr("rule_remove", map[string]any{"name": "x", "scope": "world"}); err != "scope must be one of project, global" {
		t.Fatalf("error %q", err)
	}

	h.Call("rule_install", map[string]any{"name": "canary", "source": ruleCanary})
	if err := h.CallErr("rule_remove", map[string]any{"name": "canary", "scope": "global"}); err != "Rule slot 'canary' not found in the global rules dir — see rule_list" {
		t.Fatalf("error %q", err)
	}
}
