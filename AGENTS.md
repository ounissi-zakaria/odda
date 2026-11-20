## Conventions

Code standards live in `CODING_STANDARDS.md` (thin-surface architecture,
self-contained agent-facing surfaces, code-is-source-of-truth: no prose
comments or doc comments in first-party Go — bare ADR/GLOSSARY pointer
comments and `//go:` directives are the only exceptions).

## Agent skills

### Issue tracker

Issues live as local markdown files under `.scratch/<feature>/`. See `docs/agents/issue-tracker.md`.

### Triage labels

The five canonical triage labels are used as-is (`needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`). See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: one `GLOSSARY.md` at the repo root plus `docs/adr/`. See `docs/agents/domain.md`.
