// Package watcher is fas's passive half: a background ingestion that
// processes each Flow as it lands in odda's flows.jsonl, without any
// agent action. Forward-only from its own start (ADR-0003); a single
// ingester per data dir holds an flock, others defer.
package watcher

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"odda-fas/internal/flowstore"
	"odda-fas/internal/harvest"
	"odda-fas/internal/store"
)

// Options tunes watcher timing; zero values take the defaults.
type Options struct {
	// PollInterval is how often flows.jsonl is checked for new lines.
	PollInterval time.Duration
	// LockRetry is how often a deferred session retries the flock.
	LockRetry time.Duration
}

// Watcher ingests new Flows into the Store.
type Watcher struct {
	dataDir  string
	reader   *flowstore.Reader
	store    *store.Store
	opts     Options
	lockPath string

	started     chan struct{}
	startedOnce sync.Once
}

// New builds a Watcher over odda's data dir, appending findings to st.
func New(dataDir string, st *store.Store, opts Options) *Watcher {
	if opts.PollInterval <= 0 {
		opts.PollInterval = 500 * time.Millisecond
	}
	if opts.LockRetry <= 0 {
		opts.LockRetry = 30 * time.Second
	}
	return &Watcher{
		dataDir:  dataDir,
		reader:   flowstore.NewReader(dataDir),
		store:    st,
		opts:     opts,
		lockPath: filepath.Join(dataDir, "fas", ".lock"),
		started:  make(chan struct{}),
	}
}

// Started is closed once the forward-only baseline is recorded: every
// Flow landing after this signal is this session's to harvest.
func (w *Watcher) Started() <-chan struct{} {
	return w.started
}

// Run blocks until ctx is done: it records the forward-only baseline,
// takes the ingester lock (deferring while another session holds it),
// then polls for appended index lines and ingests each new Flow. The
// baseline is taken at entry — a Flow landing while this session waits
// for the lock still lands after the session started, so it is this
// session's to harvest once the lock frees.
func (w *Watcher) Run(ctx context.Context) {
	offset := w.indexSize()
	w.startedOnce.Do(func() { close(w.started) })
	lock, ok := w.acquireLock(ctx)
	if !ok {
		return
	}
	defer lock.Close()

	ticker := time.NewTicker(w.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			offset = w.ingestNewLines(offset)
		}
	}
}

// acquireLock takes the single-ingester flock, retrying until it is
// free. Returns false when ctx is done first.
func (w *Watcher) acquireLock(ctx context.Context) (*os.File, bool) {
	for {
		f, err := os.OpenFile(w.lockPath, os.O_CREATE|os.O_RDWR, 0o644)
		if err == nil {
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
				return f, true
			}
			f.Close()
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(w.opts.LockRetry):
		}
	}
}

func (w *Watcher) indexSize() int64 {
	fi, err := os.Stat(w.reader.IndexPath())
	if err != nil {
		return 0
	}
	return fi.Size()
}

// ingestNewLines reads the index from offset and ingests every complete
// new line, returning the offset just past the last complete line.
// Incomplete trailing bytes wait for the next poll.
func (w *Watcher) ingestNewLines(offset int64) int64 {
	f, err := os.Open(w.reader.IndexPath())
	if err != nil {
		return offset
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return offset
	}
	if fi.Size() < offset { // index recreated smaller: skip to the new
		return fi.Size() // end — its content is not this session's to harvest
	}
	if fi.Size() == offset {
		return offset
	}
	buf := make([]byte, fi.Size()-offset)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return offset
	}
	complete := bytes.LastIndexByte(buf, '\n')
	if complete < 0 {
		return offset
	}
	for _, line := range bytes.Split(buf[:complete], []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec flowstore.Record
		if err := json.Unmarshal(line, &rec); err != nil {
			continue // odda guarantees well-formed lines; skip defensively
		}
		w.ingest(rec)
	}
	return offset + int64(complete) + 1
}

// ingest harvests one Flow into the Store. Error and WebSocket records
// are skipped, as are records with no readable flow dir.
func (w *Watcher) ingest(rec flowstore.Record) {
	if rec.HasError() || rec.WS {
		return
	}
	flow, err := w.reader.ReadFlow(rec)
	if err != nil {
		return
	}
	host, id := rec.Host, rec.ID
	for _, word := range harvest.Words(flow.Request) {
		_ = w.store.AppendWord(word, host, id)
	}
	for _, c := range harvest.CandidatesFromRequest(flow.Request) {
		_ = w.store.AppendCandidate(c, host, id)
	}
	if !harvest.IsTexty(flow.ContentType) {
		return // binary bodies contribute nothing past the request side
	}
	for _, word := range harvest.Words(flow.Body) {
		_ = w.store.AppendWord(word, host, id)
	}
	for _, c := range harvest.CandidatesFromBody(flow.ContentType, flow.Body) {
		_ = w.store.AppendCandidate(c, host, id)
	}
	for _, link := range harvest.LinksFromBody(flow.ContentType, flow.Body) {
		_ = w.store.AppendLink(link, host, id)
	}
	for _, s := range harvest.SecretsFromBody(flow.ContentType, flow.Body) {
		_ = w.store.AppendSecret(s.Kind, s.Value, s.Severity, host, id)
	}
}
