// Command odda-fas is fas's MCP server: a Watcher that passively
// harvests from odda's captured Flows into the Store, and the single
// guess tool. Spawned by the harness in the same project directory as
// the odda session it cooperates with. Everything passive is exposed as
// files under .odda/fas/, never as tools (ADR-0002).
package main

import (
	"context"
	"encoding/json"
	"log"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"odda-fas/internal/fas"
	"odda-fas/internal/flowstore"
	"odda-fas/internal/guess"
	"odda-fas/internal/store"
	"odda-fas/internal/watcher"
)

const version = "0.1.0"

const toolDescription = "Guess hidden parameters on a captured odda Flow: replay " +
	"it in its captured protocol with buckets of Candidate names, then binary-search " +
	"any differing response down to the single responsible name. " +
	"Passive findings live in files, not tools: links, words, candidates and " +
	"secrets are greppable JSONL under .odda/fas/; run manifests append to " +
	".odda/fas/runs.jsonl. Sends dial direct (never through odda's proxy) and " +
	"carry a fresh cache-buster on every request. On HTTP/2 Flows, header names " +
	"are protocol-forced lowercase, so header-case probing is impossible there."

// guessArgs is the guess tool's input.
type guessArgs struct {
	FlowID        string   `json:"flow_id" jsonschema:"required,ID of a captured Flow, a line in .odda/flows/flows.jsonl"`
	Where         string   `json:"where" jsonschema:"required,which surface to guess: url, body, cookies, or headers"`
	Wordlists     []string `json:"wordlists,omitempty" jsonschema:"paths to wordlist files, one parameter name per line, added to the candidate pool"`
	MaxCandidates int      `json:"max_candidates,omitempty" jsonschema:"cap on the candidate pool; 0 means uncapped"`
	Insecure      bool     `json:"insecure,omitempty" jsonschema:"skip TLS verification when replaying"`
	Proxy         string   `json:"proxy,omitempty" jsonschema:"outbound proxy URL for the replay, e.g. http://127.0.0.1:8080; default dials the target direct"`
	DelayMs       int      `json:"delay_ms,omitempty" jsonschema:"pause between requests in milliseconds"`
}

// newServer builds the MCP server with its single tool.
func newServer(orch *fas.Orchestrator) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "odda-fas", Version: version}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "guess",
		Description: toolDescription,
	}, func(ctx context.Context, req *mcp.CallToolRequest, args guessArgs) (*mcp.CallToolResult, any, error) {
		return callGuess(orch, args)
	})
	return server
}

func callGuess(orch *fas.Orchestrator, args guessArgs) (*mcp.CallToolResult, any, error) {
	// where validation lives in the engine, the single definition.
	result, runID, err := orch.Guess(fas.GuessInput{
		FlowID:        args.FlowID,
		Where:         guess.Where(args.Where),
		Wordlists:     args.Wordlists,
		MaxCandidates: args.MaxCandidates,
		Insecure:      args.Insecure,
		ProxyURL:      args.Proxy,
		DelayMs:       args.DelayMs,
	})
	if err != nil {
		return nil, nil, err
	}
	payload, err := json.Marshal(map[string]any{
		"run_id":        runID,
		"requests_sent": result.RequestsSent,
		"discovered":    result.Discovered,
	})
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}},
	}, nil, nil
}

func main() {
	dataDir := flowstore.ProjectDataDir()
	st, err := store.New(filepath.Join(dataDir, "fas"))
	if err != nil {
		log.Fatalf("fas store: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watcher.New(dataDir, st, watcher.Options{}).Run(ctx)

	server := newServer(fas.New(dataDir, st))
	if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil {
		log.Fatalf("mcp server: %v", err)
	}
}
