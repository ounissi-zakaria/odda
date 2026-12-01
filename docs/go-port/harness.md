# e2e harness API (written by the integrator in `tests/e2e/harness_test.go`)

Mirror of `tests/e2e/conftest.py`'s `Harness`, same semantics, Go spellings. Every
test file lives in package `e2e` and starts a session with `Start`.

```go
package e2e

type Harness struct {
    T       *testing.T
    DataDir string // temp data dir; also the session's working directory
    CfgHome string // temp ODDA_CONFIG_HOME holding a minimal base profile
}

func Start(t *testing.T) *Harness                              // one MCP session per test; cleanup closes it
func StartWithConfig(t *testing.T, toml string) *Harness       // project .odda/config.toml written before boot
func StartSubprocess(t *testing.T) *Harness                    // `go run ./cmd/odda mcp` over real stdio

func (h *Harness) Call(tool string, args map[string]any) any   // fails the test on a tool error; unwraps {"result": x}; returns text when unstructured
func (h *Harness) CallErr(tool string, args map[string]any) string // asserts the call errored; returns the message without "Error executing tool <name>: "
func (h *Harness) CallRaw(tool string, args map[string]any) (*mcp.CallToolResult, error)
func (h *Harness) OpenBrowser(url ...string) (bid string, tid int)
func (h *Harness) Eval(bid string, tid int, js string) string
func (h *Harness) WaitFor(bid string, tid int, expr string, timeout ...float64) string
func (h *Harness) Navigate(bid string, tid int, url string, kwargs ...map[string]any) map[string]any
func (h *Harness) PageSnapshot(bid string, tid int) string
func (h *Harness) WriteRequest(name string, raw []byte) string
func (h *Harness) FlowRecord(id string) map[string]any
func (h *Harness) FlowCount() int
func (h *Harness) FlowsWith(marker string) []map[string]any
func (h *Harness) WaitFlow(marker string) map[string]any      // polls flows.jsonl up to 10 s
func (h *Harness) FindingsFor(flowID string) []map[string]any
func (h *Harness) WaitFinding(flowID string) map[string]any
func (h *Harness) SeedSlot(family string) any                 // installs tests/e2e/fixtures/rules/<family> through rule_install (project scope)
func (h *Harness) ProxyURL() string                            // result of proxy_url
```

`map[string]any` values are what the tool returned: JSON-decoded structured
content, so numbers are `float64`. The mcp package is
`github.com/modelcontextprotocol/go-sdk/mcp` (`Client`, `ClientSession`,
`CallToolResult`).

Fixture servers come from `internal/testfix` (see go-port.md). Slot sources
for `SeedSlot` are the ported `tests/e2e/fixtures/rules/<family>/rule.js`.
