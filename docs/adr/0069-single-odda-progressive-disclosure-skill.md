# Single `odda` progressive-disclosure MCP skill

Partially supersedes ADR-0054: keeps the MCP skills extension (`skills/list`, `skills/get`, and `skill://` resources) as the sole prose docs mechanism, but consolidates the separate per-feature skills (`userscript`, `proxy-script`, `rule`) plus configuration documentation into one `odda` skill (`internal/skills/odda/`) structured for progressive disclosure.

## Decisions

- **Bundle layout**: `odda` ships one MCP skill (`skill://odda/SKILL.md`) whose body is a concise overview and routing table linking to 1-level-deep sibling reference files: `config.md`, `userscript.md`, `proxy-script.md`, and `rule.md`. Because `skills/list` and `skills/get` return only metadata and resource URIs (never bodies), agents fetch only the specific file they need via `resources/read`.
- **Direct 1-hop tool pointers**: Tool descriptions (`config_reload`, `userscript_install`, `proxy_script_install`, `rule_install`) point directly to their specific sub-file URI (`skill://odda/config.md`, `skill://odda/userscript.md`, `skill://odda/proxy-script.md`, `skill://odda/rule.md`) so tool-driven lookups stay 1-hop while skill-list discovery sees a single clean `odda` entry. Runtime-specific values that static markdown cannot carry (resolved global/project `config.toml` paths) and short operator-permission guardrails stay inline on the tool description.

## Considered Options

- **Keeping 3 separate authoring skills + adding a 4th `config` skill**: rejected — clutters harness skill lists with multiple odda entries per workspace when a single progressive-disclosure skill preserves lazy per-file loading.
- **Keeping 3 authoring skills and inlining all config documentation in `config_reload`'s description**: rejected — leaves config TOML examples, `append_ignore_hosts` semantics, and reload notes squeezed into a tool description instead of sitting beside the other reference guides under one `odda` skill.
