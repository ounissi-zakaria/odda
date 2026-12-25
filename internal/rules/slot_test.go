package rules

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/scanner"
)

func TestRuleSlotValidationMessages(t *testing.T) {
	h := startSession(t)
	for _, c := range []struct{ name, src, want string }{
		{"broken", "this is not js {{{", "Failed to load rule slot 'broken': SyntaxError:"},
		{"norules", "const x = 1;", "Rule slot 'norules' defines no module-level RULES list"},
		{"notlist", "const RULES = {};", "Rule slot 'notlist' RULES must be a list of Rule objects"},
		{"scalar", "const RULES = 42;", "Rule slot 'scalar' RULES must be a list of Rule objects"},
		{"empty", "const RULES = [];", "Rule slot 'empty' defines an empty RULES list"},
		{"elem", `const RULES = [{id: "a", severity: Severity.LOW, title: "t"}, "zzz"];`, "Rule slot 'elem' RULES[1] is a string, not a Rule"},
		{"nullelem", "const RULES = [null];", "Rule slot 'nullelem' RULES[0] is a null, not a Rule"},
		{"arrelem", "const RULES = [[]];", "Rule slot 'arrelem' RULES[0] is a Array, not a Rule"},
		{"sev", `const RULES = [{id: "a", severity: "urgent", title: "t"}];`, `Rule slot 'sev' rule 'a' severity must be a Severity (info/low/medium/high/critical) — use a Severity member, e.g. Severity.MEDIUM, or "medium"`},
		{"key", `const RULES = [{id: "a", severity: Severity.LOW, title: "t", foo: 1}];`, "Failed to load rule slot 'key': TypeError: Rule.__init__() got an unexpected keyword argument 'foo'"},
		{"noid", `const RULES = [{severity: Severity.LOW, title: "t"}];`, "Failed to load rule slot 'noid': TypeError: Rule.__init__() missing 1 required positional argument: 'id'"},
		{"badre", `const RULES = [{id: "a", severity: Severity.LOW, title: "t", body_patterns: ["("]}];`, "Failed to load rule slot 'badre': re.error:"},
		{"throwing", `throw new RangeError("boom");`, "Failed to load rule slot 'throwing': RangeError: boom"},
		{"statuses", `const RULES = [{id: "a", severity: Severity.LOW, title: "t", statuses: "200"}];`, "Failed to load rule slot 'statuses': TypeError: rule 'a': 'statuses' must be an array"},
		{"refs", `const RULES = [{id: "a", severity: Severity.LOW, title: "t", refs: [1]}];`, "Failed to load rule slot 'refs': TypeError: rule 'a': 'refs' must be an array of strings"},
		{"flag", `compile_pattern("a", "q");`, "Failed to load rule slot 'flag': ValueError: compile_pattern: unknown flag 'q'"},
		{"getter", `const RULES = [{id: "a", severity: Severity.LOW, title: "t", get body_patterns() { throw new TypeError("lazy"); }}];`, "Failed to load rule slot 'getter': TypeError: lazy"},
	} {
		err := h.installErr(c.name, c.src)
		if !strings.HasPrefix(err, c.want) {
			t.Errorf("%s: got %q, want prefix %q", c.name, err, c.want)
		}
		if !strings.HasSuffix(err, "\nA rule file must look like:\n"+RuleFileSkeleton) {
			t.Errorf("%s: skeleton missing: %q", c.name, err)
		}
	}
	if rows := h.m.List(); len(rows) != 0 {
		t.Fatalf("failed installs left rows: %v", rows)
	}
}

func TestBootSkipsBadSlotAndReportsFailure(t *testing.T) {
	dataDir, cfgHome := t.TempDir(), t.TempDir()
	h := bootSession(t, dataDir, cfgHome, func(dataDir, _ string) {
		placeSlot(t, dataDir, "bad", "this is not js {{{")
		placeSlot(t, dataDir, "keeper", canaryRule)
		placeSlot(t, dataDir, "crash", `const RULES = [{id: "user.crash", severity: Severity.LOW, title: "c", get body_patterns() { throw new RangeError("late"); }}];`)
	})
	if len(h.bootFailures) != 2 {
		t.Fatalf("boot failures %v", h.bootFailures)
	}
	for _, want := range []string{
		"Skipping project rule slot 'bad' on boot (load failed: Failed to load rule slot 'bad': SyntaxError:",
		"Skipping project rule slot 'crash' on boot (load failed: Failed to load rule slot 'crash': RangeError: late)",
	} {
		if !contains(h.bootFailures, want) {
			t.Fatalf("boot failures %v lack %q", h.bootFailures, want)
		}
	}
	var failed []map[string]any
	for _, row := range h.m.List() {
		if row["state"] == "failed" {
			failed = append(failed, row)
		}
	}
	for i, want := range []map[string]string{
		{"slot": "bad", "id": "<nil>", "severity": "<nil>", "scope": "project", "state": "failed", "error": "Failed to load rule slot 'bad': SyntaxError: Unexpected identifier"},
		{"slot": "crash", "id": "<nil>", "severity": "<nil>", "scope": "project", "state": "failed", "error": "Failed to load rule slot 'crash': RangeError: late"},
	} {
		row := failed[i]
		for key, value := range want {
			got := deref(row[key])
			if !strings.HasPrefix(got, value) {
				t.Errorf("failed row %d %s: got %q, want %q", i, key, got, value)
			}
		}
	}
	if got := h.rulesFor("user.crash"); got != nil {
		t.Fatalf("failed slot listed as rules: %v", got)
	}
	if got := h.rulesFor("user.ticket06-canary"); !reflect.DeepEqual(got, []string{"project", "keeper", "active", "medium"}) {
		t.Fatalf("keeper row %v", got)
	}
	flow := driveT33(t, h, "boot-restored")
	if h.finding(flow, "user.ticket06-canary") == nil {
		t.Fatalf("restored slot does not fire")
	}
}

func placeSlot(t *testing.T, root, name, source string) {
	t.Helper()
	dir := filepath.Join(root, "rules", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RuleFilename), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if strings.HasPrefix(item, want) {
			return true
		}
	}
	return false
}

func TestScanOverrideTimeoutIsContainedAndTheEnvRecovers(t *testing.T) {
	h := startSession(t)
	old := scanTimeout
	scanTimeout = 200 * time.Millisecond
	t.Cleanup(func() { scanTimeout = old })
	h.install("hang", `const RULES = [{
        id: "user.hang", severity: Severity.LOW, title: "hang",
        body_patterns: [String.raw`+"`never-matches-zz`"+`],
        scan(view, bodySpans) {
            if (view.record.path.indexOf("hang") >= 0) { for (;;) {} }
            return null;
        },
    }];`)
	for _, id := range []string{"hang-a", "hang-b"} {
		h.observe(storedFlowOpts(t, h.dataDir, id, []byte("x"), storedOpts{contentType: "text/plain", status: 200, query: "hang=1"}))
		if got := h.finding(id, "user.hang"); got != nil {
			t.Fatalf("timed-out scan produced a finding: %v", got)
		}
	}
	ok := h.observe(storedFlow(t, h.dataDir, "ok-flow", []byte("never-matches-zz\n"), "text/plain", 200, "", ""))
	if len(ok) != 1 || ok[0]["rule_id"] != "user.hang" {
		t.Fatalf("declarative path broken after the timeouts: %v", ok)
	}
	h.observe(storedFlowOpts(t, h.dataDir, "hang-c", []byte("never-matches-zz\n"), storedOpts{contentType: "text/plain", status: 200, query: "hang=1"}))
	if got := h.finding("hang-c", "user.hang"); got != nil {
		t.Fatalf("timed-out scan produced a finding: %v", got)
	}
}

func TestScanResultShapesAndErrors(t *testing.T) {
	h := startSession(t)
	h.install("shapes", `const RULES = [
        {id: "user.implicit", severity: Severity.LOW, title: "implicit", refs: ["rr"], scan(view) { return [{evidence: [{where: "w", offset: 3, detail: "d"}]}]; }},
        {id: "user.explicit", severity: Severity.LOW, title: "implicit title", scan(view) {
            return [{rule_id: "user.explicit", flow_id: "other-flow", severity: "critical", title: "explicit", refs: ["x"], evidence: []}];
        }},
        {id: "user.nonarray", severity: Severity.LOW, title: "n", scan(view) { return {evidence: []}; }},
        {id: "user.noevidence", severity: Severity.LOW, title: "n", scan(view) { return [{title: "t"}]; }},
        {id: "user.badsev", severity: Severity.LOW, title: "n", scan(view) { return [{severity: "urgent", evidence: []}]; }},
        {id: "user.throws", severity: Severity.LOW, title: "n", scan(view) { throw new TypeError("boom"); }},
        {id: "user.empty", severity: Severity.LOW, title: "n", scan(view) { return []; }},
        {id: "user.null", severity: Severity.LOW, title: "n", scan(view) { return null; }, body_patterns: [String.raw`+"`never-matches-zz`"+`]},
    ];`)
	got := h.observe(storedFlow(t, h.dataDir, "shape", []byte("x"), "text/plain", 200, "", ""))
	if len(got) != 2 {
		t.Fatalf("findings %s", rowsJSON(t, got))
	}
	if got[0]["rule_id"] != "user.implicit" || got[0]["flow_id"] != "shape" || got[0]["severity"] != "low" || got[0]["title"] != "implicit" {
		t.Fatalf("implicit finding %v", got[0])
	}
	if ev := got[0]["evidence"].([]any)[0].(map[string]any); ev["where"] != "w" || ev["offset"] != float64(3) || ev["detail"] != "d" {
		t.Fatalf("evidence %v", ev)
	}
	if refs := got[0]["refs"].([]any); len(refs) != 1 || refs[0] != "rr" {
		t.Fatalf("refs %v", refs)
	}
	if got[1]["rule_id"] != "user.explicit" || got[1]["flow_id"] != "other-flow" || got[1]["severity"] != "critical" || got[1]["title"] != "explicit" {
		t.Fatalf("explicit finding %v", got[1])
	}
}

func TestJSViewBinding(t *testing.T) {
	h := startSession(t)
	h.install("view", `const RULES = [{
        id: "user.view", severity: Severity.LOW, title: "view",
        scan(view, bodySpans) {
            const ev = [];
            const push = (where, detail) => ev.push({where: where, offset: 0, detail: String(detail)});
            push("id", view.record.id);
            push("ts", view.record.ts);
            push("method", view.record.method);
            push("path", view.record.path);
            push("status", view.record.status_code);
            push("browser", view.record.browser_id);
            push("dur", view.record.total_duration_ms);
            push("sha", view.record.body_sha256);
            push("req_method", view.request_method);
            push("req_path", view.request_path);
            push("query", JSON.stringify(view.request_query));
            push("req_headers", JSON.stringify(view.request_headers));
            push("res_headers", JSON.stringify(view.response_headers.split("\r\n").slice(0, 2)));
            push("ct", view.content_type);
            push("is_browser", view.is_browser);
            push("body", view.body);
            push("bytes", view.body_bytes.length + ":" + view.body_bytes[0] + ":" + view.body_bytes.constructor.name);
            push("sha1", sha1(view.body_bytes));
            push("sha256", sha256(view.body_bytes));
            push("facet", JSON.stringify(view.dataset_facet()));
            push("spans", JSON.stringify(bodySpans));
            push("purity", typeof view.record);
            return [{evidence: ev}];
        },
    }];`)
	rec := storedFlowOpts(t, h.dataDir, "v1", []byte("hello\n"), storedOpts{
		contentType: "text/plain; charset=utf-8", status: 200, query: "a=1&b=two", browserID: "b7",
		requestHeaders: []string{"Authorization: Bearer x", "Cookie: sid=1"}, responseHeaders: []string{"X-Extra: yes"},
	})
	rec.TS = "2026-12-25T22:13:55.042Z"
	got := h.observe(rec)
	if len(got) != 1 {
		t.Fatalf("findings %s", rowsJSON(t, got))
	}
	fields := map[string]string{}
	for _, item := range got[0]["evidence"].([]any) {
		ev := item.(map[string]any)
		fields[ev["where"].(string)] = ev["detail"].(string)
	}
	want := map[string]string{
		"id": "v1", "ts": "2026-12-25T22:13:55.042Z", "method": "GET", "path": "/v1.txt?a=1&b=two", "status": "200", "browser": "b7", "dur": "1",
		"sha": *rec.BodySHA256, "req_method": "GET", "req_path": "/v1.txt?a=1&b=two",
		"query":       `[["a","1"],["b","two"]]`,
		"req_headers": `[["Host","fixture.local"],["Accept","*/*"],["Authorization","Bearer x"],["Cookie","sid=1"]]`,
		"res_headers": `["HTTP/1.1 200 X","Content-Type: text/plain; charset=utf-8"]`,
		"ct":          "text/plain; charset=utf-8", "is_browser": "true", "body": "hello\n", "bytes": "6:104:Uint8Array",
		"sha1": "f572d396fae9206628714fb2ce00f72e94f2258f", "sha256": "5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03", "spans": "null", "purity": "object",
		"facet": `["GET","http","fixture.local",80,"/v1.txt?a=1&b=two","b7",200,null,".txt","HTTP/1.1 200 X\r\nContent-Type: text/plain; charset=utf-8\r\nX-Extra: yes\r\n\r\n"]`,
	}
	for key, value := range want {
		if fields[key] != value {
			t.Errorf("%s: got %q, want %q", key, fields[key], value)
		}
	}
	legacy := storedFlowOpts(t, h.dataDir, "v2", []byte("legacy\n"), storedOpts{contentType: "text/plain", status: 200})
	if legacyFields := evidenceMap(t, h.observe(legacy)); legacyFields["ts"] != "null" {
		t.Fatalf("legacy record.ts = %q, want null", legacyFields["ts"])
	}
}

func appendIndexLine(t *testing.T, dataDir string, rec flowstore.Record) {
	t.Helper()
	line, err := rec.MarshalLine()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dataDir, "flows", "flows.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

func TestFindFlowsPairsSiblingFlowsAndIsNeverMemoized(t *testing.T) {
	h := startSession(t, func(dataDir, _ string) {
		page := storedFlowOpts(t, dataDir, "page", []byte("settings page\n"), storedOpts{})
		page.Path, page.BodySHA256 = "/account/settings", nil
		appendIndexLine(t, dataDir, page)
		decoy := storedFlowOpts(t, dataDir, "decoy", []byte("settings page\n"), storedOpts{})
		decoy.Host, decoy.Path = "other.local", "/account/settings"
		appendIndexLine(t, dataDir, decoy)
		miss := storedFlowOpts(t, dataDir, "miss", []byte("another page\n"), storedOpts{})
		miss.Path = "/account/settings"
		appendIndexLine(t, dataDir, miss)
	})
	h.install("cross", `const RULES = [{
        id: "user.cross", severity: Severity.LOW, title: "cross",
        scan(view) {
            const rec = view.record;
            const ev = [];
            const push = (where, detail) => ev.push({where: where, offset: 0, detail: String(detail)});
            const twins = view.find_flows({host: rec.host, path: "/account/settings"})
                .filter(f => f.id !== rec.id && f.body_sha256 === rec.body_sha256).map(f => f.id);
            push("twins", twins.join(","));
            push("same_path", view.find_flows({host: rec.host, path: rec.path}).map(f => f.id).join(","));
            push("host_flows", view.find_flows({host: rec.host}).length);
            push("errors", view.find_flows({host: rec.host, status_code: 500}).length);
            push("dir", typeof view.data_dir + ":" + typeof view.read_data_file);
            return [{evidence: ev}];
        },
    }];`)
	for _, c := range []struct{ id, path, body, twins, samePath, hostFlows string }{
		{"x1", "/same.txt", "same\n", "", "x1", "3"},
		{"x2", "/same.txt", "same\n", "", "x1,x2", "4"},
		{"lead", "/account/settings/app.js", "settings page\n", "page", "lead", "5"},
	} {
		rec := storedFlowOpts(t, h.dataDir, c.id, []byte(c.body), storedOpts{})
		rec.Path = c.path
		got := h.observe(rec)
		if len(got) != 1 {
			t.Fatalf("%s: findings %s", c.id, rowsJSON(t, got))
		}
		fields := map[string]string{}
		for _, item := range got[0]["evidence"].([]any) {
			ev := item.(map[string]any)
			fields[ev["where"].(string)] = ev["detail"].(string)
		}
		want := map[string]string{
			"twins": c.twins, "same_path": c.samePath, "host_flows": c.hostFlows, "errors": "0", "dir": "undefined:undefined",
		}
		for key, value := range want {
			if fields[key] != value {
				t.Errorf("%s %s: got %q, want %q", c.id, key, fields[key], value)
			}
		}
	}
}

func TestJSViewMissingMaterial(t *testing.T) {
	h := startSession(t)
	h.install("missing", `const RULES = [{
        id: "user.missing", severity: Severity.LOW, title: "missing",
        scan(view) {
            const ev = [];
            const attempt = (name, fn) => { try { ev.push({where: name, offset: 0, detail: String(fn())}); } catch (e) { ev.push({where: name, offset: 0, detail: e.name + ": " + e.message}); } };
            attempt("request", () => view.request);
            attempt("request_method", () => view.request_method);
            attempt("request_query", () => view.request_query);
            attempt("request_headers", () => view.request_headers);
            attempt("response_headers", () => view.response_headers);
            attempt("body", () => view.body);
            attempt("body_bytes", () => view.body_bytes);
            attempt("content_type", () => view.content_type);
            attempt("is_browser", () => view.is_browser);
            attempt("facet", () => JSON.stringify(view.dataset_facet()));
            return [{evidence: ev}];
        },
    }];`)
	rec := storedFlowOpts(t, h.dataDir, "m1", nil, storedOpts{noRequest: true, noResponse: true, status: 0})
	got := h.observe(rec)
	fields := evidenceMap(t, got)
	want := map[string]string{
		"request":          "FileNotFoundError: no such file or directory: '" + filepath.Join(h.dataDir, "flows", "m1", "request") + "'",
		"request_method":   "FileNotFoundError: no such file or directory: '" + filepath.Join(h.dataDir, "flows", "m1", "request") + "'",
		"request_query":    "FileNotFoundError: no such file or directory: '" + filepath.Join(h.dataDir, "flows", "m1", "request") + "'",
		"request_headers":  "FileNotFoundError: no such file or directory: '" + filepath.Join(h.dataDir, "flows", "m1", "request") + "'",
		"response_headers": "FileNotFoundError: no such file or directory: '" + filepath.Join(h.dataDir, "flows", "m1", "response_headers") + "'",
		"body":             "null", "body_bytes": "null", "content_type": "null", "is_browser": "false",
		"facet": `["GET","http","fixture.local",80,"/m1.txt",null,0,null,"",null]`,
	}
	for key, value := range want {
		if fields[key] != value {
			t.Errorf("%s: got %q, want %q", key, fields[key], value)
		}
	}

	rec = storedFlowOpts(t, h.dataDir, "m2", []byte("present"), storedOpts{contentType: "text/plain", status: 200})
	if err := os.Remove(filepath.Join(h.dataDir, "flows", "m2", "response_body.txt")); err != nil {
		t.Fatal(err)
	}
	fields = evidenceMap(t, h.observe(rec))
	want = map[string]string{
		"body":       "FileNotFoundError: no such file or directory: '" + filepath.Join(h.dataDir, "flows", "m2", "response_body.txt") + "'",
		"body_bytes": "FileNotFoundError: no such file or directory: '" + filepath.Join(h.dataDir, "flows", "m2", "response_body.txt") + "'",
	}
	for key, value := range want {
		if fields[key] != value {
			t.Errorf("%s: got %q, want %q", key, fields[key], value)
		}
	}
}

func evidenceMap(t *testing.T, findings []map[string]any) map[string]string {
	t.Helper()
	if len(findings) != 1 {
		t.Fatalf("findings %s", rowsJSON(t, findings))
	}
	fields := map[string]string{}
	for _, item := range findings[0]["evidence"].([]any) {
		ev := item.(map[string]any)
		fields[ev["where"].(string)] = ev["detail"].(string)
	}
	return fields
}

func TestReadDatasetResolvesInsideTheSlotOnly(t *testing.T) {
	h := startSession(t)
	srcDir := t.TempDir()
	dataset := `{"retire-example": {"extractors": {"filecontent": ["Retire-example v§§version§§"]}, "vulnerabilities": [{"severity": "high", "below": "99", "identifiers": {"summary": "crafted"}, "info": []}]}}`
	writeFile(t, filepath.Join(srcDir, "data.json"), dataset)
	writeFile(t, filepath.Join(srcDir, "notes.txt"), "sidecar")
	writeFile(t, filepath.Join(srcDir, "rule.js"), `const RULES = [{
        id: "user.ds", severity: Severity.LOW, title: "ds",
        scan(view) {
            const out = [];
            for (const p of ["/etc/passwd", "../secret", "data.json", "missing.json", "./notes.txt", "sub/../../x"]) {
                try { out.push({where: p, offset: 0, detail: "ok:" + read_dataset(p).length}); }
                catch (e) { out.push({where: p, offset: 0, detail: e.name + ": " + e.message}); }
            }
            return [{evidence: out}];
        },
    }];`)
	src, err := os.ReadFile(filepath.Join(srcDir, "rule.js"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.m.Install("ds", string(src), filepath.Join(srcDir, "rule.js"), []string{"data.json", "notes.txt"}, "project", false)
	if err != nil {
		t.Fatal(err)
	}
	wantRules(t, res, "assets", "data.json", "notes.txt")
	slot := filepath.Join(h.dataDir, "rules", "ds")
	if got := listFiles(t, slot); !reflect.DeepEqual(got, []string{"data.json", "notes.txt", "rule.js"}) {
		t.Fatalf("slot dir %v", got)
	}
	fields := evidenceMap(t, h.observe(storedFlow(t, h.dataDir, "ds1", []byte("x"), "text/plain", 200, "", "")))
	want := map[string]string{
		"/etc/passwd":  "Error: read_dataset: '/etc/passwd' must be a relative path inside the slot",
		"../secret":    "Error: read_dataset: '../secret' escapes the slot directory",
		"sub/../../x":  "Error: read_dataset: 'sub/../../x' escapes the slot directory",
		"data.json":    "ok:" + strconv.Itoa(utf8.RuneCountInString(dataset)),
		"./notes.txt":  "ok:7",
		"missing.json": "FileNotFoundError: no such file or directory: '" + filepath.Join(slot, "missing.json") + "'",
	}
	for key, value := range want {
		if fields[key] != value {
			t.Errorf("%s: got %q, want %q", key, fields[key], value)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRetirejsBodyCorpusCoversTheDataset(t *testing.T) {
	h := startSession(t)
	src, path := fixtureSource(t, "retirejs")
	if _, err := h.m.Install("retirejs", src, path, fixtureAssets(t, path), "project", false); err != nil {
		t.Fatal(err)
	}
	var rule *scanner.Rule
	for _, r := range h.s.Rules() {
		if r.ID == "js.outdated-library" {
			rule = r
		}
	}
	if rule == nil || rule.Scan == nil {
		t.Fatalf("retirejs rule not registered with a scan override")
	}
	var dataset map[string]struct {
		Extractors struct {
			Filecontent []string `json:"filecontent"`
		} `json:"extractors"`
	}
	if err := json.Unmarshal(readFixture(t, filepath.Join("rules", "retirejs", "jsrepository.json")), &dataset); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, entry := range dataset {
		total += len(entry.Extractors.Filecontent)
	}
	if len(rule.Compiled.BodyCorpus) != total {
		t.Fatalf("body corpus has %d patterns, dataset has %d filecontent extractors", len(rule.Compiled.BodyCorpus), total)
	}
	t.Logf("retirejs corpus: %d libraries, %d filecontent patterns", len(dataset), total)
}
