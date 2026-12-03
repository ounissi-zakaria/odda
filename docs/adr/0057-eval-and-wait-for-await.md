# `eval` and `wait_for` await, each at the level that keeps its old semantics

`eval` handed the script to a plain `globalThis.eval`, so a top-level `await` was a parse-time `SyntaxError` and agents fell back to `.then()` chains. Wrapping every script in an async function would have fixed that but silently dropped two behaviours agents relied on: a statement list yields its last completion value (`let a = 1; a + 1` → 2), and `var` lands on the page's global object. So the script first runs exactly as before; only when it fails to parse *and* mentions `await` is it re-run as `(async () => (<expr>))()`, then as a statement body that must `return` its value. `eval` also gains a deadline (30 s by default, `timeout: 0` for none): a never-settling promise used to pin the tool call forever.

`wait_for` could not take that route: Playwright's in-page poller treats a returned promise as truthy on the spot, so a promise-returning expression resolved to `{}` on the first poll and an `await` could never be awaited. It now polls from the driver (every 25 ms) through the same page function as `eval`, wrapped in an async `try`/`catch`, so ADR-0014's "a throw is falsy" stands. The cost is up to 25 ms of latency after the condition flips where request-animation-frame polling reacted within a frame; timeouts still surface as `TimeoutError` and a closed tab still surfaces as a closed tab.

## Consequences

- `eval` accepts `await` in expressions; a statement list that awaits must `return` its value (one without `return` yields `undefined`), and a statement list that does not await keeps its completion value.
- An `eval` that outlives `timeout` fails with a timeout error while the script keeps running in the page; there is no way to cancel page JavaScript.
- `wait_for` awaits promises and `await` in its expression and keeps polling until the awaited value is truthy.
- A poll cut short by a navigation (the page's execution context destroyed mid-evaluation) is retried in the new document, as Playwright's own poller did; any other driver error ends the wait.
