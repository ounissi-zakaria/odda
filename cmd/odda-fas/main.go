// See ADR-0002.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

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
	"any differing response down to the single responsible name. Every probe is " +
	"paired with a same-shape junk-name control, so input that is merely reflected in " +
	"the response is not reported. Two baseline replays decide the comparison surface: " +
	"when they differ from each other (a target that rewrites every response), probes " +
	"are compared by status code only and the result notes it, since body diffs on " +
	"such a flow are noise. Sends dial direct (never through odda's proxy) and " +
	"carry a fresh cache-buster on every request. Each run appends a status:running line " +
	"to .odda/fas/runs.jsonl at start and a completion line at the end, and rewrites " +
	".odda/fas/progress.json every 25 requests; cancelling the tool call stops the run. " +
	"On HTTP/2 Flows, header names are protocol-forced lowercase, so header-case " +
	"probing is impossible there."

type guessArgs struct {
	FlowID        string   `json:"flow_id" jsonschema:"required,ID of a captured Flow, a line in .odda/flows/flows.jsonl"`
	Where         string   `json:"where" jsonschema:"required,which surface to guess: url, body, cookies, or headers"`
	Wordlists     []string `json:"wordlists,omitempty" jsonschema:"paths to wordlist files, one parameter name per line, added to the candidate pool"`
	MaxCandidates int      `json:"max_candidates,omitempty" jsonschema:"cap on the candidate pool; 0 means uncapped"`
	Insecure      bool     `json:"insecure,omitempty" jsonschema:"skip TLS verification when replaying"`
	Proxy         string   `json:"proxy,omitempty" jsonschema:"outbound proxy URL for the replay, e.g. http://127.0.0.1:8080; default dials the target direct"`
	DelayMs       int      `json:"delay_ms,omitempty" jsonschema:"pause between requests in milliseconds"`
}

func newServer(orch *fas.Orchestrator) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "odda-fas", Version: version}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "guess",
		Description: toolDescription,
	}, func(ctx context.Context, req *mcp.CallToolRequest, args guessArgs) (*mcp.CallToolResult, any, error) {
		return callGuess(ctx, orch, args)
	})
	return server
}

func callGuess(ctx context.Context, orch *fas.Orchestrator, args guessArgs) (*mcp.CallToolResult, any, error) {
	result, runID, err := orch.Guess(ctx, fas.GuessInput{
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
		"notes":         result.Notes,
		"cancelled":     result.Cancelled,
	})
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}},
	}, nil, nil
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "guess" {
		if err := runGuessCLI(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "guess:", err)
			os.Exit(1)
		}
		return
	}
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

func runGuessCLI(args []string) error {
	in, err := parseGuessArgs(args)
	if err != nil {
		return err
	}
	dataDir := flowstore.ProjectDataDir()
	st, err := store.New(filepath.Join(dataDir, "fas"))
	if err != nil {
		return err
	}
	in.Progress = func(sent int) {
		fmt.Fprintf(os.Stderr, "sent %d\n", sent)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, runID, err := fas.New(dataDir, st).Guess(ctx, *in)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{
		"run_id":        runID,
		"requests_sent": result.RequestsSent,
		"discovered":    result.Discovered,
		"notes":         result.Notes,
		"cancelled":     result.Cancelled,
	})
	if err != nil {
		return err
	}
	fmt.Println(string(payload))
	return nil
}

func parseGuessArgs(args []string) (*fas.GuessInput, error) {
	fs := flag.NewFlagSet("guess", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	in := &fas.GuessInput{}
	where := fs.String("where", "", "url|body|cookies|headers")
	fs.StringVar(&in.FlowID, "flow", "", "flow id from .odda/flows/flows.jsonl")
	fs.IntVar(&in.MaxCandidates, "max-candidates", 0, "cap on the candidate pool; 0 means uncapped")
	fs.IntVar(&in.DelayMs, "delay-ms", 0, "pause between requests in milliseconds")
	fs.StringVar(&in.ProxyURL, "proxy", "", "outbound proxy URL for the replay")
	fs.BoolVar(&in.Insecure, "insecure", false, "skip TLS verification when replaying")
	wordlists := fs.String("wordlists", "", "comma-separated wordlist file paths")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	in.Where = guess.Where(*where)
	if in.FlowID == "" || !guess.ValidWhere(in.Where) {
		return nil, fmt.Errorf("-flow and -where (url|body|cookies|headers) are required")
	}
	for _, p := range strings.Split(*wordlists, ",") {
		if p != "" {
			in.Wordlists = append(in.Wordlists, p)
		}
	}
	return in, nil
}
