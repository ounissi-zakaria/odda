# odda is one Go binary; only the browser driver stays Node
Partially superseded by ADR-0056 — `node` on `PATH` is no longer a requirement: a usable `node` is preferred and a pinned Node.js is fetched when absent; the driver stays Node.

Python odda was one process whose pieces fought over the GIL: a body-regex
rule over a large response stalled the proxy and every tool with it. The port
moves the whole product to Go — proxy, browser manager, flow store, scanner,
request crafting, FAS and the MCP server — so the scan drain, the proxy's
connection goroutines and the tools run in parallel in one process. The one
exception is the browser driver: patchright has no Go port and its stealth
patches live in its Node driver (the Python package was itself a wrapper over
that driver), so odda embeds the npm `patchright` package, materializes it to
the cache dir on boot, and drives it through a spawned `node` process over a
newline-delimited JSON-RPC shim (`internal/driverjs/driverjs/shim.js`). The shim exposes
named operations only (launch, goto, evaluate, aria snapshot, click by ref,
CDP send, …); the Go side never speaks Playwright's own protocol, so a
patchright bump audits one file. Rejected: chromedp and rod (no stealth —
`Runtime.enable` on the main world is detectable, and the `chromiumSwitches`
set is gone), playwright-go (bundles a Node driver anyway and carries none of
patchright's patches), and re-implementing the patches in Go (per-version drift
against the driver's `coreBundle.js`, which the drift audit in AGENTS.md
already guards on the pin). Accepted costs: `node` on `PATH` at runtime, a
binary ~18 MB larger, and a second runtime to keep patched.
