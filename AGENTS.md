# AGENTS.md

`odda` is a Go package for browser automation and HTTP traffic capture, exposed as a stdio MCP server.

- MCP is the surface: `odda mcp` is the *only* odda process. The MCP server owns the proxy, the browser manager, the scanner, and the flow store; the harness spawns one process per agent session. It spawns one Node driver process (`internal/driver`, JS shim under `internal/driverjs/`) for the browser side.
- The remaining CLI surface is helpers: `odda mcp` (the server) and `odda init-chrome-profile` (interactive, human-run — configures the base profile Chrome sessions are seeded from); the version probe is the `--version`/`-V` flag, not a subcommand.
- Response bodies and `flows.jsonl` are stored in `.odda/` under the MCP process's working directory.

## Build / run

Go 1.26 or later, a C toolchain (tree-sitter is cgo), Node.js 20+ on `PATH` (a pinned Node.js is fetched when it is missing or older, ADR-0056), Chrome and TigerVNC's `Xvnc` on `PATH`.

```bash
go build ./...
go install ./cmd/odda
```

## Useful commands

```bash
gofmt -l . && go vet ./...
go test ./internal/...                      # unit tests, no Chrome needed (except the driver, browser, and display packages)
docker build -t odda-test -f tests/e2e/Dockerfile .   # e2e runner image: Go, Chrome, Xvnc, Node — build once
e2e() { docker run --rm --init -v "$PWD":/app -v odda-e2e-mod:/go/pkg/mod -v odda-e2e-cache:/home/odda/.cache odda-test "$@"; }
e2e go test ./tests/e2e/ -run TestName            # one e2e test (real Chrome, real proxy, real fixture servers)
e2e                                               # the full e2e suite
go test ./tests/e2e/ -run TestName          # host run, for debugging (same Chrome, Node and Xvnc requirements)
```

The suite runs inside Docker (commands above, from the repo root; the two named volumes keep the module, build, and driver caches warm between runs), so test browsers never reach your desktop. `tests/e2e/` holds one Go test file per former scrut document, driving the in-process MCP server (`mcp.NewState` + `mcp.NewServer` over an in-memory transport, see `tests/e2e/harness_test.go`) with real Chrome, the real proxy, and in-process fixture servers (`internal/testfix`). Each test gets its own MCP session, data dir, and config home, so tests run in parallel safely. Iterate on one test first, then run the full suite to confirm nothing else broke.

**When running tests, read the full output.** Do not pipe test commands through `grep`, `head`, `tail`, or any truncation. Grep for a pass/fail marker and you will miss the failure context (the diff block, the stderr traceback, which test actually failed) and end up re-running the suite to recover what the first run already told you. The Bash tool captures the full output to a file when it exceeds the display window — read that file with the Read tool (offset/limit) instead of truncating on the shell side.

## Conventions

Code standards live in `CODING_STANDARDS.md` (thin-CLI architecture, tool results/errors, release consistency, self-contained agent-facing surfaces, code-is-source-of-truth: no prose comments in first-party Go — bare ADR/CONTEXT.md pointer comments are the only exception). The patchright pin's drift-audit *procedure* stays here: on a bump of `patchright` in `internal/driverjs/driverjs/package.json`, audit `internal/chromeargs/chromeargs.go` against the new `chromiumSwitches` block in the installed driver's `coreBundle.js` (search `init_chromiumSwitches` under `internal/driverjs/driverjs/node_modules/patchright-core/`): diff the disabled-features list against the driver's `disabledFeatures` array and the switches list against the driver's desktop `chromiumSwitches()` resolution (the driver's `_innerDefaultArgs` calls it with no options — the `android: true` branch that drops `--disable-sync` only fires on the Android path, not `launch_persistent_context`). Confirm two deliberate exclusions stay absent: `--password-store=basic` and `--use-mock-keychain` (real system keychain so seeded cookies persist). Confirm `--disable-blink-features=AutomationControlled` (stealth) stays present — no e2e test checks `navigator.webdriver`, so the pin + this note are the only guards against a silent stealth regression.

## Agent skills

### Issue tracker

Issues are tracked as local markdown files under `.scratch/`. See `docs/agents/issue-tracker.md`.

### Triage labels

The five canonical roles use their default names: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context repo — one `CONTEXT.md` + `docs/adr/` at the repo root. See `docs/agents/domain.md`.
