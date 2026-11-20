// Package fas ties the halves together: the Watcher's Store feeds the
// guess orchestrator, which is the single MCP tool's implementation.
package fas

import (
	"fmt"
	"time"

	"odda-fas/internal/flowstore"
	"odda-fas/internal/guess"
	"odda-fas/internal/store"
	"odda-fas/internal/words"
)

// GuessInput is one invocation of the guess tool.
type GuessInput struct {
	FlowID        string
	Where         guess.Where // url | body | cookies | headers
	Wordlists     []string    // operator Wordlist file paths
	MaxCandidates int         // 0 → uncapped
	Insecure      bool
	ProxyURL      string
	DelayMs       int
}

// Orchestrator runs guesses against Flows in one odda data dir.
type Orchestrator struct {
	dataDir string
	reader  *flowstore.Reader
	store   *store.Store
}

// New builds the orchestrator over an odda data dir and its fas Store.
func New(dataDir string, st *store.Store) *Orchestrator {
	return &Orchestrator{dataDir: dataDir, reader: flowstore.NewReader(dataDir), store: st}
}

// Guess runs one guess run against the captured Flow and appends the
// run manifest to the Store. It returns the engine result and the
// manifest's run id.
func (o *Orchestrator) Guess(in GuessInput) (guess.RunResult, string, error) {
	rec, err := o.findFlow(in.FlowID)
	if err != nil {
		return guess.RunResult{}, "", err
	}
	flow, err := o.reader.ReadFlow(rec)
	if err != nil {
		return guess.RunResult{}, "", fmt.Errorf("flow %s: %w", in.FlowID, err)
	}
	target := guess.ParseTarget(rec, flow.Request, flow.ResponseHeaders)

	candidates, err := o.candidatePool(in, rec.Host)
	if err != nil {
		return guess.RunResult{}, "", err
	}

	sender, err := guess.NewSender(guess.SenderOptions{
		IsH2:     target.IsH2,
		Insecure: in.Insecure,
		ProxyURL: in.ProxyURL,
	})
	if err != nil {
		return guess.RunResult{}, "", err
	}

	start := time.Now()
	result, err := guess.RunGuess(sender, target, guess.RunOptions{
		Where:      in.Where,
		Candidates: candidates,
		Delay:      time.Duration(in.DelayMs) * time.Millisecond,
	})
	if err != nil {
		return guess.RunResult{}, "", err
	}

	runID := newRunID()
	manifest := map[string]any{
		"run_id":           runID,
		"ts":               time.Now().UTC().Format(time.RFC3339),
		"flow_id":          in.FlowID,
		"host":             rec.Host,
		"where":            string(in.Where),
		"wordlists":        in.Wordlists,
		"max_candidates":   in.MaxCandidates,
		"insecure":         in.Insecure,
		"proxy":            in.ProxyURL,
		"delay_ms":         in.DelayMs,
		"candidates_count": len(candidates),
		"requests_sent":    result.RequestsSent,
		"duration_ms":      time.Since(start).Milliseconds(),
		"discovered":       result.Discovered,
	}
	if err := o.store.AppendRun(manifest); err != nil {
		return result, runID, fmt.Errorf("run %s: manifest not recorded: %w", runID, err)
	}
	return result, runID, nil
}

func (o *Orchestrator) findFlow(flowID string) (flowstore.Record, error) {
	recs, err := o.reader.Records()
	if err != nil {
		return flowstore.Record{}, fmt.Errorf("flows.jsonl: %w", err)
	}
	for _, rec := range recs {
		if rec.ID == flowID {
			if rec.HasError() {
				return flowstore.Record{}, fmt.Errorf("flow %s recorded a network error, nothing to guess against", flowID)
			}
			return rec, nil
		}
	}
	return flowstore.Record{}, fmt.Errorf("no flow %s in flows.jsonl", flowID)
}

// candidatePool assembles the run's Candidate pool: bundled lists by
// where, the Store's harvested Candidates for the host, then every
// referenced Wordlist file. Deduped, first-seen order, optionally
// capped.
func (o *Orchestrator) candidatePool(in GuessInput, host string) ([]string, error) {
	var pool []string
	switch in.Where {
	case guess.WhereHeaders:
		pool = append(pool, words.Headers()...)
	default:
		pool = append(pool, words.Params()...)
	}
	pool = append(pool, words.WafParams()...) // always included
	if harvested, err := o.store.CandidatesForHost(host); err == nil {
		pool = append(pool, harvested...)
	}
	for _, path := range in.Wordlists {
		names, err := words.LoadFile(path)
		if err != nil {
			return nil, err
		}
		pool = append(pool, names...)
	}

	seen := map[string]bool{}
	var out []string
	for _, name := range pool {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
		if in.MaxCandidates > 0 && len(out) >= in.MaxCandidates {
			break
		}
	}
	return out, nil
}

func newRunID() string {
	return time.Now().UTC().Format("20060102T150405.000000000")
}
