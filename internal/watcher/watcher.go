// See ADR-0003.
package watcher

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"odda-fas/internal/flowstore"
	"odda-fas/internal/harvest"
	"odda-fas/internal/store"
)

type Options struct {
	PollInterval time.Duration
	LockRetry    time.Duration
}

type Watcher struct {
	dataDir     string
	reader      *flowstore.Reader
	store       *store.Store
	opts        Options
	lockPath    string
	seenBody    map[string]bool
	started     chan struct{}
	startedOnce sync.Once
	bodySkips   atomic.Int64
}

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
		seenBody: map[string]bool{},
		started:  make(chan struct{}),
	}
}

func (w *Watcher) Started() <-chan struct{} {
	return w.started
}

func (w *Watcher) BodySkips() int64 {
	return w.bodySkips.Load()
}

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
	if fi.Size() < offset {
		return fi.Size()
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
			continue
		}
		w.ingest(rec)
	}
	return offset + int64(complete) + 1
}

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
		return
	}
	// See ADR-0005.
	key := strings.Join([]string{host, rec.BodySHA256}, "\x00")
	if rec.BodySHA256 != "" && w.seenBody[key] {
		w.bodySkips.Add(1)
		return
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
	if rec.BodySHA256 != "" && len(flow.Body) > 0 {
		w.seenBody[key] = true
	}
}
