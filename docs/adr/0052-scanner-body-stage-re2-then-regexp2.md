# The body stage scans with RE2 first, regexp2 for the shapes RE2 refuses, and no Vectorscan

Supersedes ADR-0037 (the Vectorscan body-stage database); its guarantees
carry over — findings byte-identical whatever path a pattern takes, one pass
per body. The database's own exclusions went with it: patterns that can
match the empty string and over-budget bounded repeats scan like any other,
behind the literal gates, as they did on Python's stdlib path. Go has no
maintained Vectorscan binding, and the measured cost that
shaped ADR-0037 was the engine's own: bounded repeats unrolled into one state
per step, compiling for seconds or never. So the Go scanner builds no
multi-pattern database. Every pattern compiles with the standard library's
RE2 `regexp` when RE2 expresses it — literals, classes, alternation, bounded
repeats, at linear time with no catastrophic backtracking — and only the
shapes RE2 refuses (backreferences, lookarounds, `{n,m}` over 1000,
possessive and atomic groups) fall to `dlclark/regexp2`, a pure-Go
backtracking engine with a per-match timeout. Before any regex runs, one
literal-prefilter pass over the body checks each pattern's required literals
(`passes_literal_gates`), so a body that contains none of a pattern's
literals never pays its regex; a bounded repeat costs nothing to compile
because nothing is unrolled. Results are memoized per `body_sha256` and
ruleset epoch, the drain runs on a pool of `min(NumCPU-1, 4)` goroutines, and
the forward-only and arrival-time invariants of ADR-0034 are kept. The
trade-off is per-pattern cost on large bodies where Vectorscan scanned the
whole ruleset in one pass; in Go the goroutines are real ones, so a slow scan
no longer stalls the proxy or the tools, which was the point of the port.

## Amendment (2026-12-03): anchored literal confirmation

When a pattern's literal gates are all satisfied by literals that occur
inside the pattern itself (an internal literal anchor), the scanner skips
the full-body regex and instead confirms matches only within a bounded
prefix window behind each gate-literal occurrence — the window width is
the longest possible run of runes before the anchor, budgeted in max-UTF-8
bytes. Gate literals must be at least 2 characters to qualify, and anchors
are used only when the gate set is fully covered by anchorable literals.
Case-insensitive literals anchor the same way on ASCII bodies, where
folding is byte-length-preserving; folded literals on non-ASCII bodies,
or any pattern whose gates are not fully covered, fall back to the
full-body scan behind the literal prefilter.
