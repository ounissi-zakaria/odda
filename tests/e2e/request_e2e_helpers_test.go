package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// See ADR-0019, ADR-0020, ADR-0021.

// resultOf unwraps {"result": x} the way odda_tool's structured content is
// shaped, from a raw call result.
func resultOf(t *testing.T, r *mcp.CallToolResult) map[string]any {
	t.Helper()
	sc := normalize(r.StructuredContent)
	m, ok := sc.(map[string]any)
	if !ok || len(m) != 1 {
		t.Fatalf("structured content %v, want a one-key result wrapper", sc)
	}
	inner, has := m["result"]
	if !has {
		t.Fatalf("structured content %v has no result key", sc)
	}
	return asMap(inner)
}

func flowFile(t *testing.T, h *Harness, flowID, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.DataDir, "flows", flowID, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func raceSpreadMS(t *testing.T, raceFile string) float64 {
	t.Helper()
	data, err := os.ReadFile(raceFile)
	if err != nil {
		t.Fatal(err)
	}
	var ts []int64
	for _, line := range strings.Fields(string(data)) {
		n, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			t.Fatalf("race line %q: %v", line, err)
		}
		ts = append(ts, n)
	}
	if len(ts) < 2 {
		t.Fatalf("%s has %d timestamps", raceFile, len(ts))
	}
	lo, hi := ts[0], ts[0]
	for _, v := range ts[1:] {
		lo, hi = min(lo, v), max(hi, v)
	}
	return float64(hi-lo) / 1e6
}

func readMetaJSON(t *testing.T, h *Harness, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.DataDir, "requests", name, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("meta.json %q: %v", b, err)
	}
	return m
}
