package scanner

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"sync"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
)

// See ADR-0055.
type flowIndex struct {
	dataDir string
	mu      sync.RWMutex
	recs    []flowstore.Record
	byHost  map[string][]int32
	byPath  map[string][]int32
}

func newFlowIndex(dataDir string) *flowIndex {
	fx := &flowIndex{dataDir: dataDir, byHost: map[string][]int32{}, byPath: map[string][]int32{}}
	recs, err := flowstore.ReadRecords(dataDir)
	if err != nil {
		return fx
	}
	for _, rec := range recs {
		fx.add(rec)
	}
	return fx
}

func (fx *flowIndex) add(rec flowstore.Record) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.recs = append(fx.recs, rec)
	i := int32(len(fx.recs) - 1)
	key := rec.Host + "\n" + rec.Path
	fx.byHost[rec.Host] = append(fx.byHost[rec.Host], i)
	fx.byPath[key] = append(fx.byPath[key], i)
}

func (fx *flowIndex) find(host, path string, status *int) []flowstore.Record {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	idx := fx.byHost[host]
	if path != "" {
		idx = fx.byPath[host+"\n"+path]
	}
	out := make([]flowstore.Record, 0, len(idx))
	for _, i := range idx {
		r := &fx.recs[i]
		if status != nil && (r.StatusCode == nil || *r.StatusCode != *status) {
			continue
		}
		fx.fill(r)
		out = append(out, *r)
	}
	return out
}

func (fx *flowIndex) fill(r *flowstore.Record) {
	if r.BodySHA256 != nil || r.BodyFile == nil {
		return
	}
	body, err := os.ReadFile(r.BodyPath(fx.dataDir))
	if err != nil {
		return
	}
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	r.BodySHA256 = &digest
}
