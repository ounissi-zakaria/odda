package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestConfigSetOptStringAndSchema(t *testing.T) {
	var empty configSetIn
	if err := json.Unmarshal([]byte(`{}`), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.Upstream.set {
		t.Fatal("omitted upstream marked set")
	}

	var emptyStr configSetIn
	if err := json.Unmarshal([]byte(`{"upstream":""}`), &emptyStr); err != nil {
		t.Fatal(err)
	}
	if !emptyStr.Upstream.set || emptyStr.Upstream.val != "" {
		t.Fatalf("empty string upstream = %+v", emptyStr.Upstream)
	}

	var nullVal configSetIn
	if err := json.Unmarshal([]byte(`{"upstream":null}`), &nullVal); err != nil {
		t.Fatal(err)
	}
	if !nullVal.Upstream.set || nullVal.Upstream.val != "" {
		t.Fatalf("null upstream = %+v", nullVal.Upstream)
	}

	var setVal configSetIn
	if err := json.Unmarshal([]byte(`{"upstream":"http://127.0.0.1:8080","insecure":true}`), &setVal); err != nil {
		t.Fatal(err)
	}
	if !setVal.Upstream.set || setVal.Upstream.val != "http://127.0.0.1:8080" || setVal.Insecure == nil || !*setVal.Insecure {
		t.Fatalf("set upstream = %+v", setVal)
	}

	srv := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "test", Version: "0"}, nil)
	var got configSetIn
	addCtx(srv, &sdkmcp.Tool{Name: "config_set", Description: "test", InputSchema: configSetSchema}, func(_ context.Context, in configSetIn) (any, error) {
		got = in
		return map[string]any{"set": in.Upstream.set, "val": in.Upstream.val}, nil
	})

	ctx := context.Background()
	st, ct := sdkmcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "c", Version: "0"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	res, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{Name: "config_set", Arguments: map[string]any{"upstream": nil}})
	if err != nil || res.IsError {
		t.Fatalf("upstream:null failed: %v %+v", err, res)
	}
	if !got.Upstream.set || got.Upstream.val != "" {
		t.Fatalf("handler got %+v", got)
	}

	res, err = cs.CallTool(ctx, &sdkmcp.CallToolParams{Name: "config_set", Arguments: map[string]any{"upstream": ""}})
	if err != nil || res.IsError {
		t.Fatalf("upstream:\"\" failed: %v %+v", err, res)
	}
	if !got.Upstream.set || got.Upstream.val != "" {
		t.Fatalf("handler got %+v", got)
	}

	res, err = cs.CallTool(ctx, &sdkmcp.CallToolParams{Name: "config_set", Arguments: map[string]any{"max_browsers": nil}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(*sdkmcp.TextContent).Text, "validating") {
		t.Fatalf("expected schema rejection for max_browsers:null, got %+v", res)
	}

	res, err = cs.CallTool(ctx, &sdkmcp.CallToolParams{Name: "config_set", Arguments: map[string]any{"ignore_hosts": []string{"*.gvt1.com"}}})
	if err != nil || res.IsError {
		t.Fatalf("ignore_hosts array failed: %v %+v", err, res)
	}
	if got.IgnoreHosts == nil || len(*got.IgnoreHosts) != 1 || (*got.IgnoreHosts)[0] != "*.gvt1.com" {
		t.Fatalf("handler got ignore_hosts %+v", got.IgnoreHosts)
	}

	res, err = cs.CallTool(ctx, &sdkmcp.CallToolParams{Name: "config_set", Arguments: map[string]any{"ignore_hosts": []string{}}})
	if err != nil || res.IsError {
		t.Fatalf("ignore_hosts empty array failed: %v %+v", err, res)
	}
	if got.IgnoreHosts == nil || len(*got.IgnoreHosts) != 0 {
		t.Fatalf("handler got ignore_hosts %+v", got.IgnoreHosts)
	}

	res, err = cs.CallTool(ctx, &sdkmcp.CallToolParams{Name: "config_set", Arguments: map[string]any{"ignore_hosts": nil}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(*sdkmcp.TextContent).Text, "validating") {
		t.Fatalf("expected schema rejection for ignore_hosts:null, got %+v", res)
	}
}
