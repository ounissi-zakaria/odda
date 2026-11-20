# Embed jsluice and accept the CGo dependency

JS analysis uses github.com/BishopFox/jsluice (MIT), which parses through
tree-sitter CGo bindings. Cost: cross-compiling fas needs a C toolchain per
target. Regex-only extraction (pure Go, xnLinkFinder-style) was rejected as the
primary JS engine because it misses URLs assembled from string concatenation
and object properties — dynamically built URLs are exactly the Links worth
finding. The regex pass still runs on all text bodies as a complement.

jsluice has no tagged release; consumers pin a pseudo-version. No
jsluice-templates repo exists; custom patterns ride the `UserPatterns` JSON
API.
