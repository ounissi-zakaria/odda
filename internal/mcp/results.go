package mcp

import (
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func shapeResult(v any) *mcp.CallToolResult {
	switch x := v.(type) {
	case nil:
		return &mcp.CallToolResult{StructuredContent: map[string]any{"result": nil}}
	case string:
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: x}}, StructuredContent: map[string]any{"result": x}}
	case map[string]any:
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: prettyJSON(x)}}, StructuredContent: x}
	case []map[string]any:
		items := make([]any, len(x))
		for i, item := range x {
			items[i] = item
		}
		return listResult(items)
	case []any:
		if x == nil {
			x = []any{}
		}
		return listResult(x)
	default:
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: prettyJSON(x)}}, StructuredContent: map[string]any{"result": x}}
	}
}

func listResult(items []any) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: prettyJSON(items)}},
		StructuredContent: map[string]any{"result": items},
	}
}

func prettyJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}
