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
vendored: its URL and secret extraction, which odda-fas used to harvest
links, is ported to tree-sitter queries in `internal/ast`, with a parity test
against the extraction odda-fas produced on the same corpus.
