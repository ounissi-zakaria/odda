# One parse tree per JavaScript source, shared by every consumer

The scanner's structural stage (ADR-0053) and the FAS harvest (ADR-0046) each
parsed the same captured JavaScript — the whole body of a JS response, every
inline `<script>` of an HTML page — and when both needed one body they parsed
it twice, within a second of each other. `ast.Parse` now keys trees by the
SHA-256 of the source bytes: a second consumer of the same bytes joins the
parse in flight or takes the finished tree, and `Tree.Close` releases the
caller's reference instead of deleting the tree.

Finished trees stay in a least-recently-used cache bounded at 1,000,000 nodes
and 2,048 entries (about 100 bytes per node measured on this repository's
3.5 MB driver bundle, whose 882,000 nodes fit once, so about 100 MB); a tree
larger than the budget is shared only while in flight. The cache lives
inside `internal/ast`, so the two pipelines keep their own queues and need no
knowledge of each other.

## Consequences

- An `ast` matcher on a rule costs its query alone when another consumer has
  or is building the tree — about 10 ms per 150 KB and 200 ms per 3.5 MB
  measured, against about 40 ms and 900 ms for a parse of its own.
- A tree that a consumer still holds survives its eviction; it is deleted when
  the last handle closes. A handle dropped without `Close` is released by the
  garbage collector.
- The same bundle served by several hosts, which the harvest revisits per
  host, is parsed once while it stays cached.
- An HTML page's inline scripts reach the harvest as each `script` element's
  text and the scanner as each script's span of the raw body: the same bytes,
  so one tree — unless a script carries carriage returns, which the HTML
  parser turns into line feeds before the harvest sees them. Such a page is
  parsed once per pipeline.
- Up to about 100 MB of trees stay resident between consumers where trees were
  previously freed as soon as used.
- Rejected: handing the tree from one pipeline to the other inside a single
  stage. That ties the scanner's and FAS's queues together; the cache gets the
  sharing without it.
