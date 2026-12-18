package mcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ounissi-zakaria/odda/internal/skills"
	"github.com/ounissi-zakaria/odda/internal/version"
)

const Instructions = "All traffic that goes through the proxy (including browser traffic) is captured as flows under .odda/flows/ — driving the browser is capture. flows.jsonl is the append-only index. Response bodies are stored decoded. WebSocket traffic: the 101 handshake (proxied, or opened directly via single-name `request_send`) is a normal flow record with \"ws\": true, and each message appends one line to flows/<id>/ws.jsonl ({\"from\": client|server, \"opcode\": text|binary, \"content\", \"ts\"}, plus \"injected\": true on messages sent via `ws_send`; binary frames are latin-1-escaped — embedded ASCII stays greppable and every byte round-trips when content is decoded as latin-1) until the terminal close record. Open WebSockets in this session are listed by `ws_list` and targeted by `flow_id` in `ws_send` and `ws_close`. Captured flows are passively scanned while the session lives and findings append to .odda/scanner/findings.jsonl; flows that predate the session are never scanned. Browsers and tabs are addressed explicitly: browser tools take a `browser_id`, tab tools a `tab_id`; nothing is implicit. Reference guides (configuration, userscripts, proxy-scripts, scanner rules) are served as the odda skill: `skill://odda/SKILL.md` (`skill://odda/config.md`, `skill://odda/userscript.md`, `skill://odda/proxy-script.md`, `skill://odda/rule.md`)."

func NewServer(st *State) *mcp.Server {
	caps := &mcp.ServerCapabilities{}
	caps.AddExtension(skills.ExtensionID, nil)
	s := mcp.NewServer(&mcp.Implementation{Name: "odda", Version: version.Version, Description: "Browser automation and HTTP traffic capture for agents."}, &mcp.ServerOptions{Instructions: Instructions, Capabilities: caps})
	registerTools(s, st)
	registerVersion(s)
	registerSkills(s)
	return s
}

func registerVersion(s *mcp.Server) {
	const uri = "odda://version"
	s.AddResource(&mcp.Resource{URI: uri, Name: "version", Description: "odda version", MIMEType: "text/plain", Size: int64(len(version.Version))}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: "text/plain", Text: version.Version}}}, nil
	})
}

func Run(ctx context.Context, st *State) error {
	return NewServer(st).Run(ctx, &mcp.StdioTransport{})
}

type ListSkillsResult struct {
	mcp.ResultBase
	ResultType string         `json:"resultType"`
	Skills     []skills.Skill `json:"skills"`
	TTLMS      int            `json:"ttlMs"`
	CacheScope string         `json:"cacheScope"`
}

type GetSkillParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}

type GetSkillResult struct {
	mcp.ResultBase
	Skill      skills.Skill `json:"skill"`
	TTLMS      int          `json:"ttlMs"`
	CacheScope string       `json:"cacheScope"`
}

func registerSkills(s *mcp.Server) {
	all, err := skills.All()
	if err != nil {
		panic(err)
	}
	for _, sk := range all {
		for _, f := range sk.Resources {
			data, mime, _ := skills.Read(f.URI)
			name := f.URI
			desc := ""
			if f.URI == sk.URI {
				name, _ = sk.Frontmatter["name"].(string)
				desc, _ = sk.Frontmatter["description"].(string)
			}
			uri := f.URI
			text := string(data)
			mimeType := mime
			resourceName := name
			s.AddResource(&mcp.Resource{URI: uri, Name: resourceName, Description: desc, MIMEType: mimeType, Size: int64(len(data))}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: mimeType, Text: text}}}, nil
			})
		}
	}
	mcp.AddReceivingCustomMethod(s, "skills/list", func(context.Context, *mcp.ServerSession, *mcp.ListResourcesParams) (*ListSkillsResult, error) {
		return &ListSkillsResult{ResultType: "complete", Skills: all, TTLMS: 300000, CacheScope: "public"}, nil
	})
	mcp.AddReceivingCustomMethod(s, "skills/get", func(ctx context.Context, _ *mcp.ServerSession, p *GetSkillParams) (*GetSkillResult, error) {
		sk, ok := skills.Get(p.URI)
		if !ok {
			return nil, mcp.ResourceNotFoundError(p.URI)
		}
		return &GetSkillResult{Skill: sk, TTLMS: 300000, CacheScope: "public"}, nil
	})
}
