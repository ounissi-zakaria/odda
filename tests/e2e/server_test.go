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
	for _, want := range []string{"browser_open", "browser_close", "browser_list", "tabs_list", "tabs_open", "tabs_close", "dialog_handle", "navigate", "eval", "wait_for", "screenshot", "page_snapshot", "page_find", "page_click", "page_fill", "page_hover", "page_upload", "event_listeners", "cookies_list", "cookies_clear", "cookies_set", "request_clone", "request_new", "request_send", "ws_list", "ws_send", "ws_close", "proxy_url", "config_get", "config_set", "coverage_start", "coverage_snapshot", "coverage_stop", "wrap_calls_add", "wrap_access_add", "wrap_list", "wrap_remove", "wrap_dump", "wrap_clear", "logpoint_add", "logpoint_list", "logpoint_remove", "logpoint_dump", "logpoint_clear", "userscript_install", "userscript_list", "userscript_remove", "proxy_script_install", "proxy_script_list", "proxy_script_remove", "rule_install", "rule_list", "rule_remove", "rule_disable", "rule_enable", "fas_guess"} {
		if !names[want] {
			t.Errorf("tool %s missing", want)
		}
	}
	if len(res.Tools) != 56 {
		t.Errorf("got %d tools, want 56", len(res.Tools))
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
	if len(listed.Skills) != 3 {
		t.Fatalf("got %d skills, want 3", len(listed.Skills))
	}
	uris := map[string]bool{}
	for _, sk := range listed.Skills {
		uris[sk.URI] = true
		if sk.Frontmatter["name"] == nil || sk.Frontmatter["description"] == nil {
			t.Errorf("%s: frontmatter incomplete: %v", sk.URI, sk.Frontmatter)
		}
		if len(sk.Resources) == 0 || !strings.HasPrefix(sk.Resources[0].Digest, "sha256:") || sk.Resources[0].Size == 0 || sk.Resources[0].URI != sk.URI {
			t.Errorf("%s: manifest incomplete: %+v", sk.URI, sk.Resources)
		}
	}
	for _, want := range []string{"skill://userscript/SKILL.md", "skill://proxy-script/SKILL.md", "skill://rule/SKILL.md"} {
		if !uris[want] {
			t.Errorf("skill %s missing", want)
		}
	}
	got, err := mcp.CallCustomMethod[*getSkillParams, *getSkillOut](context.Background(), h.session, "skills/get", &getSkillParams{URI: "skill://rule/SKILL.md"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Skill.URI != "skill://rule/SKILL.md" {
		t.Fatalf("skills/get returned %+v", got.Skill)
	}
	read, err := h.session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "skill://rule/SKILL.md"})
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Contents) == 0 || !strings.HasPrefix(read.Contents[0].Text, "---\nname: rule\n") {
		t.Fatalf("rule skill content: %+v", read.Contents)
	}
}
