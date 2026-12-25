package mcp

import (
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestShapeResultListsEmitSingleJSONArrayBlock(t *testing.T) {
	cases := []struct {
		name  string
		input any
		want  int
	}{
		{
			name: "map slice",
			input: []map[string]any{
				{"name": "a", "value": "1"},
				{"name": "b", "value": "2"},
			},
			want: 2,
		},
		{
			name:  "empty map slice",
			input: []map[string]any{},
			want:  0,
		},
		{
			name:  "nil map slice",
			input: []map[string]any(nil),
			want:  0,
		},
		{
			name:  "any slice",
			input: []any{map[string]any{"id": "00001"}, map[string]any{"id": "00002"}},
			want:  2,
		},
		{
			name:  "empty any slice",
			input: []any{},
			want:  0,
		},
		{
			name:  "nil any slice",
			input: []any(nil),
			want:  0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := shapeResult(tc.input)
			if len(res.Content) != 1 {
				t.Fatalf("len(Content) = %d, want 1", len(res.Content))
			}
			tcBlock, ok := res.Content[0].(*mcp.TextContent)
			if !ok {
				t.Fatalf("Content[0] type = %T, want *mcp.TextContent", res.Content[0])
			}
			var decoded []any
			if err := json.Unmarshal([]byte(tcBlock.Text), &decoded); err != nil {
				t.Fatalf("Content[0].Text is not a valid JSON array: %v\n%s", err, tcBlock.Text)
			}
			if decoded == nil || len(decoded) != tc.want {
				t.Fatalf("decoded = %#v (len %d), want len %d", decoded, len(decoded), tc.want)
			}
			sc, ok := res.StructuredContent.(map[string]any)
			if !ok {
				t.Fatalf("StructuredContent = %T", res.StructuredContent)
			}
			items, ok := sc["result"].([]any)
			if !ok || items == nil || len(items) != tc.want {
				t.Fatalf("StructuredContent.result = %#v, want non-nil len %d", sc["result"], tc.want)
			}
		})
	}
}
