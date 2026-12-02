package e2e

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func brPluckRef(t *testing.T, snapshot, text, pattern string) string {
	t.Helper()
	re := regexp.MustCompile(pattern)
	for _, line := range strings.Split(snapshot, "\n") {
		if strings.Contains(line, text) {
			m := re.FindStringSubmatch(line)
			if m == nil {
				t.Fatalf("no %s on line: %q", pattern, line)
			}
			return m[1]
		}
	}
	t.Fatalf("no snapshot line contains %q", text)
	return ""
}

func brSitePath(base, name string) string {
	return strings.TrimSuffix(base, "/") + "/" + name
}

func brHas(rows []map[string]any, args []any, ret any) bool {
	for _, x := range rows {
		if brEqual(x["args"], args) && brEqual(x["ret"], ret) {
			return true
		}
	}
	return false
}

func brSansDisplayURLs(rows []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		trimmed := map[string]any{}
		for k, v := range row {
			if k != "vnc_url" && k != "novnc_url" {
				trimmed[k] = v
			}
		}
		out = append(out, trimmed)
	}
	return out
}

func brRows(t *testing.T, v any) []map[string]any {
	t.Helper()
	list := asList(v)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("row is not an object: %v", item)
		}
		out = append(out, m)
	}
	return out
}

func brTabs(t *testing.T, browserRow map[string]any) []map[string]any {
	t.Helper()
	return brRows(t, browserRow["tabs"])
}

func brTabTotal(t *testing.T, rows []map[string]any) int {
	t.Helper()
	n := 0
	for _, b := range rows {
		n += len(brTabs(t, b))
	}
	return n
}

func brSortedByID(rows []map[string]any) []map[string]any {
	out := append([]map[string]any{}, rows...)
	sort.SliceStable(out, func(i, j int) bool { return asStr(out[i]["browser_id"]) < asStr(out[j]["browser_id"]) })
	return out
}

func brCallWithin(h *Harness, limit time.Duration, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	type outcome struct {
		r   *mcp.CallToolResult
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		r, err := h.CallRaw(tool, args)
		ch <- outcome{r, err}
	}()
	select {
	case o := <-ch:
		return o.r, o.err
	case <-time.After(limit):
		return nil, fmt.Errorf("%s did not return within %s", tool, limit)
	}
}

func brUnwrap(r *mcp.CallToolResult) any {
	if r.StructuredContent != nil {
		sc := normalize(r.StructuredContent)
		if m, ok := sc.(map[string]any); ok && len(m) == 1 {
			if inner, has := m["result"]; has {
				return inner
			}
		}
		return sc
	}
	if len(r.Content) > 0 {
		return brText(r, 0)
	}
	return nil
}

func brCallWithinOK(h *Harness, limit time.Duration, tool string, args map[string]any) any {
	h.T.Helper()
	return brUnwrap(brRawWithinOK(h, limit, tool, args))
}

func brRawWithinOK(h *Harness, limit time.Duration, tool string, args map[string]any) *mcp.CallToolResult {
	h.T.Helper()
	r, err := brCallWithin(h, limit, tool, args)
	if err != nil {
		h.T.Fatal(err)
	}
	if r.IsError {
		h.T.Fatalf("%s errored: %s", tool, texts(r))
	}
	return r
}

func brExpectDialog(h *Harness, v any, typ, message, defaultValue string, tid int) {
	h.T.Helper()
	d, ok := asMap(v)["dialog"].(map[string]any)
	if !ok {
		h.T.Fatalf("no dialog note in %v", v)
	}
	want := map[string]any{"type": typ, "message": message, "default_value": defaultValue, "tab_id": float64(tid)}
	if !brEqual(d, want) {
		h.T.Fatalf("dialog note = %v, want %v", d, want)
	}
}

func brEqual(a, b any) bool {
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ab) == string(bb)
}

func brContentTypes(r *mcp.CallToolResult) []string {
	types := []string{}
	for _, c := range r.Content {
		switch c.(type) {
		case *mcp.TextContent:
			types = append(types, "text")
		case *mcp.ImageContent:
			types = append(types, "image")
		}
	}
	return types
}

func brText(r *mcp.CallToolResult, i int) string { return r.Content[i].(*mcp.TextContent).Text }

func brDecodeJPEG(t *testing.T, path string) image.Image {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func brMagentaish(r, g, b uint32) bool {
	return r > 200<<8 && b > 200<<8 && g < 120<<8
}

func brMagentaAt(img image.Image, x, y int) bool {
	for xx := x - 4; xx <= x+4; xx++ {
		for yy := y - 4; yy <= y+4; yy++ {
			if image.Pt(xx, yy).In(img.Bounds()) {
				r, g, b, _ := img.At(xx, yy).RGBA()
				if brMagentaish(r, g, b) {
					return true
				}
			}
		}
	}
	return false
}

func brHasChip(img image.Image, x, y int) bool {
	b := img.Bounds()
	for xx := max(x-40, b.Min.X); xx < min(x+40, b.Max.X); xx++ {
		for yy := max(y-30, b.Min.Y); yy < min(y+30, b.Max.Y); yy++ {
			r, g, bl, _ := img.At(xx, yy).RGBA()
			if !brMagentaish(r, g, bl) {
				continue
			}
			run := 0
			for k := yy; k < min(b.Max.Y, yy+12); k++ {
				r, g, bl, _ := img.At(xx, k).RGBA()
				if !brMagentaish(r, g, bl) {
					break
				}
				run++
			}
			if run >= 8 {
				return true
			}
		}
	}
	return false
}

func brPortOpen(port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func brReadCSV(t *testing.T, text string) ([]string, []map[string]string) {
	t.Helper()
	r := csv.NewReader(strings.NewReader(text))
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatalf("legend csv: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("empty legend")
	}
	header := rows[0]
	out := []map[string]string{}
	for _, row := range rows[1:] {
		if len(row) != len(header) {
			t.Fatalf("legend row %v does not match header %v", row, header)
		}
		m := map[string]string{}
		for i, k := range header {
			m[k] = row[i]
		}
		out = append(out, m)
	}
	return header, out
}

func brSetCookieURL(site, marker string, cookies ...string) string {
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		parts = append(parts, "header=set-cookie:"+brQuote(c))
	}
	return fmt.Sprintf("%s/?marker=%s&%s", site, marker, strings.Join(parts, "&"))
}

func brQuote(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0xF])
	}
	return b.String()
}

func brJSON(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("json %q: %v", text, err)
	}
	return v
}

func brTabCount(t *testing.T, m map[string]any) int {
	t.Helper()
	return int(asFloat(m["tab_count"]))
}
