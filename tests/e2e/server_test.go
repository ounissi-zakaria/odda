package e2e

import (
	"context"
	"encoding/json"
	"maps"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestToolsListExposesTheFrozenSurface(t *testing.T) {
	t.Parallel()
	h := Start(t)
	res, err := h.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range res.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"browser_open", "browser_close", "browser_list", "tabs_list", "tabs_open", "tabs_close", "dialog_handle", "navigate", "eval", "wait_for", "screenshot", "page_snapshot", "page_find", "page_click", "page_fill", "page_hover", "page_upload", "event_listeners", "cookies_list", "cookies_clear", "cookies_set", "request_clone", "request_new", "request_send", "ws_list", "ws_send", "ws_close", "proxy_url", "config_get", "config_reload", "coverage_start", "coverage_snapshot", "coverage_stop", "wrap_calls_add", "wrap_access_add", "wrap_list", "wrap_remove", "wrap_dump", "wrap_clear", "logpoint_add", "logpoint_list", "logpoint_remove", "logpoint_dump", "logpoint_clear", "scripts_list", "script_search", "userscript_install", "userscript_list", "userscript_remove", "proxy_script_install", "proxy_script_list", "proxy_script_remove", "rule_install", "rule_list", "rule_remove", "rule_disable", "rule_enable", "fas_guess"} {
		if !names[want] {
			t.Errorf("tool %s missing", want)
		}
	}
	if names["config_set"] {
		t.Error("deprecated tool config_set still exposed")
	}
	if len(res.Tools) != 58 {
		t.Errorf("got %d tools, want 58", len(res.Tools))
	}
}

func TestToolDescriptionsOpenWithTheirSchema(t *testing.T) {
	t.Parallel()
	h := Start(t)
	res, err := h.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{}
		for name := range schema.Properties {
			want[name] = false
		}
		for _, name := range schema.Required {
			want[name] = true
		}
		got := map[string]bool{}
		head, _, _ := strings.Cut(tool.Description, ". ")
		if list, ok := strings.CutPrefix(head, "Takes "); ok && list != "nothing" {
			list = strings.TrimSuffix(list, " (`*` = required)")
			for _, part := range strings.Split(list, ", ") {
				got[strings.Trim(part, "`*")] = strings.HasSuffix(part, "*")
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: description %q disagrees with schema %v", tool.Name, head, want)
		}
	}
}

func TestVersionAndProxyURLAreReadOnly(t *testing.T) {
	t.Parallel()
	h := Start(t)
	if v := h.ReadResource("odda://version"); v == "" {
		t.Fatal("version empty")
	}
	url := h.Call("proxy_url", map[string]any{}).(string)
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("proxy_url %q", url)
	}
	cfg := asMap(h.Call("config_get", map[string]any{}))
	if cfg["vnc_bind"] != "127.0.0.1" {
		t.Fatalf("config_get %v", cfg)
	}
	reloaded := h.ReloadConfig()
	if reloaded["vnc_bind"] != "127.0.0.1" || len(asList(reloaded["changed"])) != 0 {
		t.Fatalf("no-op config_reload %v", reloaded)
	}
}

func TestProxyURLDescriptionPointsToWorkingCACert(t *testing.T) {
	t.Parallel()
	h := Start(t)
	res, err := h.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var desc string
	for _, tool := range res.Tools {
		if tool.Name == "proxy_url" {
			desc = tool.Description
		}
	}
	wantCert := filepath.Join(h.CfgHome, "ca", "ca.crt")
	if !strings.Contains(desc, wantCert) {
		t.Fatalf("proxy_url description %q does not contain %q", desc, wantCert)
	}
	dyn := e2efix.DynServer(t)
	out, err := exec.Command("curl", "-sS", "--max-time", "30", "-x", h.ProxyURL(), "--cacert", wantCert, dyn.TLSBase()+"/?body=ca-verified").CombinedOutput()
	if err != nil {
		t.Fatalf("curl with --cacert failed: %v\n%s", err, out)
	}
	if string(out) != "ca-verified" {
		t.Fatalf("curl body = %q, want %q", out, "ca-verified")
	}
	h.WaitFlow("ca-verified")
}

func TestConfigReloadDescriptionPointsToConfigPathsAndSkill(t *testing.T) {
	t.Parallel()
	h := Start(t)
	res, err := h.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var desc string
	for _, tool := range res.Tools {
		if tool.Name == "config_reload" {
			desc = tool.Description
		}
	}
	for _, want := range []string{
		filepath.Join(h.CfgHome, "config.toml"),
		filepath.Join(h.DataDir, "config.toml"),
		"skill://odda/config.md",
		"without explicit user permission",
	} {
		if !strings.Contains(desc, want) {
			t.Fatalf("config_reload description %q lacks %q", desc, want)
		}
	}
}

func TestToolErrorsCarryMessagesVerbatim(t *testing.T) {
	t.Parallel()
	h := Start(t)
	if got := h.CallErr("navigate", map[string]any{"browser_id": "aaaaa", "tab_id": 1, "url": "http://x", "wait_until": "bogus"}); !strings.Contains(got, "wait_until must be one of") {
		t.Fatalf("got %q", got)
	}
	if got := h.CallErr("rule_disable", map[string]any{}); got != "Pass exactly one of name or id" {
		t.Fatalf("got %q", got)
	}
}

type skillManifest struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

type skillEntry struct {
	URI         string          `json:"uri"`
	Frontmatter map[string]any  `json:"frontmatter"`
	Resources   []skillManifest `json:"resources"`
}

type listSkillsOut struct {
	mcp.ResultBase
	Skills []skillEntry `json:"skills"`
}

type getSkillParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}

type getSkillOut struct {
	mcp.ResultBase
	Skill skillEntry `json:"skill"`
}

func TestSkillsExtensionIsServed(t *testing.T) {
	t.Parallel()
	h := Start(t)
	listed, err := mcp.CallCustomMethod[*mcp.ListResourcesParams, *listSkillsOut](context.Background(), h.session, "skills/list", &mcp.ListResourcesParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Skills) != 1 {
		t.Fatalf("got %d skills, want 1", len(listed.Skills))
	}
	sk := listed.Skills[0]
	if sk.URI != "skill://odda/SKILL.md" {
		t.Fatalf("skill URI = %q, want skill://odda/SKILL.md", sk.URI)
	}
	if sk.Frontmatter["name"] != "odda" || sk.Frontmatter["description"] == nil {
		t.Errorf("%s: frontmatter incomplete: %v", sk.URI, sk.Frontmatter)
	}
	resURIs := map[string]bool{}
	for _, r := range sk.Resources {
		resURIs[r.URI] = true
		if !strings.HasPrefix(r.Digest, "sha256:") || r.Size == 0 {
			t.Errorf("%s: resource manifest incomplete: %+v", r.URI, r)
		}
	}
	for _, want := range []string{"skill://odda/SKILL.md", "skill://odda/config.md", "skill://odda/userscript.md", "skill://odda/proxy-script.md", "skill://odda/rule.md"} {
		if !resURIs[want] {
			t.Errorf("skill resource %s missing", want)
		}
	}
	got, err := mcp.CallCustomMethod[*getSkillParams, *getSkillOut](context.Background(), h.session, "skills/get", &getSkillParams{URI: "skill://odda/SKILL.md"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Skill.URI != "skill://odda/SKILL.md" {
		t.Fatalf("skills/get returned %+v", got.Skill)
	}
	read, err := h.session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "skill://odda/SKILL.md"})
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Contents) == 0 || !strings.HasPrefix(read.Contents[0].Text, "---\nname: odda\n") {
		t.Fatalf("odda skill content: %+v", read.Contents)
	}
	cfgRead, err := h.session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "skill://odda/config.md"})
	if err != nil || len(cfgRead.Contents) == 0 || !strings.Contains(cfgRead.Contents[0].Text, "append_ignore_hosts") {
		t.Fatalf("config skill reference: err=%v contents=%+v", err, cfgRead)
	}
}
