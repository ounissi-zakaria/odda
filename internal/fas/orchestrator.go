package fas

import (
	"context"
	"fmt"
	"time"

	"odda-fas/internal/flowstore"
	"odda-fas/internal/guess"
	"odda-fas/internal/store"
	"odda-fas/internal/words"
)

type GuessInput struct {
	FlowID        string
	Where         guess.Where
	Wordlists     []string
	MaxCandidates int
	Insecure      bool
	ProxyURL      string
	DelayMs       int
	Progress      func(sent int)
}

type Orchestrator struct {
	dataDir string
	reader  *flowstore.Reader
	store   *store.Store
}

func New(dataDir string, st *store.Store) *Orchestrator {
	return &Orchestrator{dataDir: dataDir, reader: flowstore.NewReader(dataDir), store: st}
}

// See ADR-0007.
func (o *Orchestrator) Guess(ctx context.Context, in GuessInput) (guess.RunResult, string, error) {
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

	runID := newRunID()
	if err := o.store.AppendRun(map[string]any{
		"run_id":           runID,
		"ts":               time.Now().UTC().Format(time.RFC3339),
		"flow_id":          in.FlowID,
		"host":             rec.Host,
		"where":            string(in.Where),
		"candidates_count": len(candidates),
		"status":           "running",
	}); err != nil {
		return guess.RunResult{}, runID, fmt.Errorf("run %s: running manifest not recorded: %w", runID, err)
	}

	sender, err := guess.NewSender(guess.SenderOptions{
		IsH2:     target.IsH2,
		Insecure: in.Insecure,
		ProxyURL: in.ProxyURL,
	})
	if err != nil {
		return guess.RunResult{}, runID, err
	}

	start := time.Now()
	result, err := guess.RunGuess(ctx, sender, target, guess.RunOptions{
		Where:      in.Where,
		Candidates: candidates,
		Delay:      time.Duration(in.DelayMs) * time.Millisecond,
		Progress: func(sent int) {
			if in.Progress != nil {
				in.Progress(sent)
			}
			if sent > 1 && sent%25 != 0 {
				return
			}
			_ = o.store.WriteProgress(map[string]any{
				"run_id": runID,
				"where":  string(in.Where),
				"sent":   sent,
				"ts":     time.Now().UTC().Format(time.RFC3339),
			})
		},
	})
	if err != nil {
		_ = o.store.AppendRun(map[string]any{
			"run_id": runID,
			"ts":     time.Now().UTC().Format(time.RFC3339),
			"status": "error",
			"error":  err.Error(),
		})
		return guess.RunResult{}, runID, err
	}

	status := "ok"
	if result.Cancelled {
		status = "cancelled"
	}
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
		"notes":            result.Notes,
		"status":           status,
	}
	if err := o.store.AppendRun(manifest); err != nil {
		return result, runID, fmt.Errorf("run %s: manifest not recorded: %w", runID, err)
	}
	_ = o.store.WriteProgress(map[string]any{
		"run_id": runID,
		"where":  string(in.Where),
		"sent":   result.RequestsSent,
		"status": status,
		"ts":     time.Now().UTC().Format(time.RFC3339),
	})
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

func (o *Orchestrator) candidatePool(in GuessInput, host string) ([]string, error) {
	var pool []string
	switch in.Where {
	case guess.WhereHeaders:
		pool = append(pool, words.Headers()...)
	default:
		pool = append(pool, words.Params()...)
	}
	pool = append(pool, words.WafParams()...)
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
