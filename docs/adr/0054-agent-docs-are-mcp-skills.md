# Agent docs are served as MCP skills, not resources

Supersedes ADR-0038 (the rule guide as the one docs resource); partially superseded by ADR-0069 (the three separate skills consolidate into one `odda` progressive-disclosure skill with sibling reference files). The three
authoring guides — userscript, proxy-script, scanner rule — are MCP skills:
the server implements the skills extension (`skills/list`, `skills/get`) and
exposes each `SKILL.md` as a `skill://` resource; harnesses that understand
skills load them on demand, and the rest read the resource. The content
moves out of the surfaces' exception (a resource only for what no tool
surface can carry) into the mechanism built for exactly that: progressive
disclosure, a description that says when to load it, and a body the agent
fetches when it is about to author. Rejected: keeping a docs resource
(harnesses do not surface resources as lazily-loaded instructions; the agent
must guess the URI) and folding the guides into tool descriptions (ADR-0038
already showed a description cannot carry an API reference and worked
examples). Tool descriptions keep a one-line pointer to the skill. The four
surfaces of CODING_STANDARDS are unchanged for everything that is not an
authoring guide.
