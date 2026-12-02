# Structured matchers run on tree-sitter, and tree-sitter is the one cgo dependency

Rules gain three matcher kinds beyond regexes over raw text: `ast` (a
tree-sitter query over JavaScript bodies and inline `<script>` bodies), `dom`
(a CSS selector over HTML, via goquery), and `json` (a path lookup over JSON
bodies). The rules corpus was already matching JavaScript and HTML as strings
— URL and secret extraction, `eval` of dynamic input, script `src`
fingerprints — because that is what the targets are made of; a parse tree
makes those rules precise (no false positives on the same words inside a
comment or a string) and cheap (one parse per body, shared by every rule).
tree-sitter is the parser because it parses the web's languages fault-
tolerantly at multi-megabyte sizes and because queries are declarative, so a
rule author writes a pattern, not a tree walk. The official Go binding
(`github.com/tree-sitter/go-tree-sitter`) is a cgo wrapper around the C
core, so odda carries cgo for exactly this one package — the one exception to
a pure-Go dependency set, justified by there being no pure-Go incremental
parser for JavaScript and HTML of this quality; the price is a C toolchain at
build time, which the prebuilt release binaries spare users. jsluice is not
vendored: the URL extraction odda-fas used to harvest links is ported to
tree-sitter queries in `internal/ast`, gated as a superset of jsluice on every
corpus file; its secret extraction is not ported (see Consequences).

## Consequences

The URL extraction in `internal/ast` is a deliberate superset of jsluice on
modern bundles, and byte parity with it is not a goal. jsluice's 2023
tree-sitter-javascript grammar mis-lexes top-level `import{}` bundles
(template-literal roles swap, so real strings become `string_fragment`s),
`)]}'`-prefixed JSON documents and nested templates, and it drops the links
those files carry; matching its output would mean reproducing those parse
failures, which takes its old tree-sitter core, and neither that grammar nor
that core is vendored. The corpus gate (`TestJSLinksCorpusParity`) therefore
asserts that every jsluice link is kept and that the output is byte-identical
outside an allowlist of the files where jsluice under-extracts.
