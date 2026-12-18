## Agent-facing surfaces are self-contained

Agent-facing text lives in four surfaces — tool descriptions, server
instructions, tool results, error messages — plus the Skills exception
below (`odda://docs/*` and the rule-guide resource are gone; agents learn
from the surfaces and the Skills). All surfaces state behavior itself and
never cite repo-internal references (ADR numbers, internal module/class/CDP
API names, repo paths, CLI flag dialect); the reader is an agent with no
repo access.

- Tool descriptions are one line: the name-level contract. Only contracts an
  agent cannot infer and would silently get wrong get more (request-file
  wire-faithful vs frame-source, wrap/logpoint effect timing).
- `addCtx` prefixes every description with the parameter signature derived
  from the input struct (``Takes `browser_id`*, `tab_id`*, … (`*` = required).``),
  so the first line alone names the arguments; it is generated, never written.
- Constraints live in the error that fires, with the fix — not in the
  description. Describe what exists, never what to do: no "prefer X", no
  workflows, no usage recipes. The one exception is explicit
  operator-permission guardrails on destructive or host-impacting tool
  parameters (e.g. warning the agent not to change host-resource or
  network-bind settings without user permission).
- Server instructions carry the session mental model only (capture invariant,
  `flows.jsonl` index, body decode semantics, browser/tab addressing), phrased
  as what exists.
- Results teach their own shape: legends, sentinels, and cap notes ride on
  the result and are documented nowhere else.

**The Skills exception**: reference and authoring guides are bundled into the
single `odda` Skill served through the MCP skills extension
(`io.modelcontextprotocol/skills`, `skill://odda/SKILL.md` and its 1-level-deep
reference files `config.md`, `userscript.md`, `proxy-script.md`, `rule.md` via
`resources/read`). A reference file belongs in the Skill only for content no
line-shaped tool surface can carry and an agent cannot proceed without (schemas,
API references, worked examples); everything else goes to the four surfaces,
where it belongs. Skills are authored with progressive disclosure and embedded
under `internal/skills/odda/`.

A pointer to a guide names the exact resource URI
(`skill://odda/proxy-script.md`), never a bare skill name: `skill://odda`
resolves against the harness's own skill registry and fails.

## Code is the only source of truth

Internal code carries no prose: no comments, no doc comments. Behavior is
stated by the code itself — names, types, structure — or by the ADR it
points to, never paraphrased beside it: a paraphrase drifts while the
code moves on, and the doc becomes the lie. The only comments allowed:

- a bare pointer, one line, never rationale in its own words:
  `// See ADR-0022.` / `// See ADR-0003, ADR-0004.` / `// See CONTEXT.md`;
- tool directives, their same-line reason included (it is part of the
  directive): `//go:embed ...`, `//go:build ...`, `//nolint:...`.

Tool descriptions exist only where an agent consumes them verbatim: the
`&mcp.Tool{Description: ...}` literals in `internal/mcp`. CLI help lives in
flag usage strings, never doc comments. Scope: all first-party Go under
`cmd/`, `internal/`, and `tests/` (vendored trees exempt: `internal/display/novnc/`,
`internal/driverjs/driverjs/node_modules/`). Reviewers: flag any comment that is
neither a citation nor a directive — the fix is code that says it, or an ADR
it points to.

## Architecture: thin surface, deep library

The CLI stays thin; automation logic belongs in library modules
(`internal/browser`, `internal/proxy`, `internal/request`, ...) and is
exposed as MCP tools in `internal/mcp` — one `mcp.AddTool` per capability,
handlers calling the library layer.

## Tool results and errors

Tool results are shaped the way the Python SDK shaped them (`shapeResult` in
`internal/mcp`): a map is the structured payload and its JSON the text;
strings, lists, and raw values arrive wrapped as `{"result": ...}` with one
text block per list element. The harness dedupes the structured channel
against the text blocks, so no server-side workaround exists. `screenshot`
is the one exception: it returns only content blocks — the path text, an
optional CSV legend, and the inline JPEG image block (ADR 0027, ADR 0029).
Every handler error reaches the agent as a tool error with the message
verbatim; the server never exits on one. A misuse the agent can fix by
changing its call (bad params, unknown name or id, already in that state,
closed tab) is an anticipated error — `errs.BrowserOperationError` or
`errs.ToolParamError`, raised by the handler that sees it — and is not
logged. Any other error is returned too and logged as `unexpected tool
error`, so the bug stays visible. Timeout errors report seconds, matching
the `timeout` arguments the agent passed.

## Release consistency

The version lives in one place, `internal/version`, baked into the binary at
build time; the publish workflow refuses a tag that disagrees with it.

Version bumps happen only on explicit request: the user merges dev branches
first and increments the version afterwards, so never touch the version on a
dev branch unless asked.

## Dependencies

`patchright` stays pinned to an exact version in `internal/driverjs/driverjs/package.json`,
never ranged, and its `node_modules` is committed so the embedded driver
builds from a fresh clone. A bump requires the `chromeargs` drift audit —
the audit protocol itself lives in AGENTS.md (procedure, not rule). Every
cgo dependency is justified in an ADR.
