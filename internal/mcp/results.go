package mcp

import (
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// shapeResult renders a tool's value the way the Python SDK did: a dict is
// the structured payload and its JSON the text; anything else is wrapped
// as {"result": value} with one text block per element of a list.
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
		content := make([]mcp.Content, 0, len(x))
		for i, item := range x {
			items[i] = item
			content = append(content, &mcp.TextContent{Text: prettyJSON(item)})
		}
		return &mcp.CallToolResult{Content: content, StructuredContent: map[string]any{"result": items}}
	case []any:
		content := make([]mcp.Content, 0, len(x))
		for _, item := range x {
			content = append(content, &mcp.TextContent{Text: textOf(item)})
		}
		return &mcp.CallToolResult{Content: content, StructuredContent: map[string]any{"result": x}}
	default:
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: textOf(x)}}, StructuredContent: map[string]any{"result": x}}
	}
}

func textOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return prettyJSON(v)
}

func prettyJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}
