package ast

import (
	"container/list"
	"crypto/sha256"
	"fmt"
	"runtime"
	"sync"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// See ADR-0058.
const (
	defaultParseCacheNodes   = 1_000_000
	defaultParseCacheEntries = 2048
)

type parseEntry struct {
	key    [32]byte
	tree   *sitter.Tree
	nodes  uint64
	err    error
	ready  chan struct{}
	refs   int
	cached bool
	elem   *list.Element
}

type parseCache struct {
	mu           sync.Mutex
	entries      map[[32]byte]*parseEntry
	order        *list.List
	nodes        uint64
	limitNodes   uint64
	limitEntries int

	parses, hits, shared uint64
}

func newParseCache(limitNodes uint64, limitEntries int) *parseCache {
	return &parseCache{
		entries:      map[[32]byte]*parseEntry{},
		order:        list.New(),
		limitNodes:   limitNodes,
		limitEntries: limitEntries,
	}
}

var sharedParseCache = newParseCache(defaultParseCacheNodes, defaultParseCacheEntries)

type ParseStats struct {
	Parses  uint64
	Hits    uint64
	Shared  uint64
	Entries int
	Nodes   uint64
}

func ParseCacheStats() ParseStats {
	c := sharedParseCache
	c.mu.Lock()
	defer c.mu.Unlock()
	return ParseStats{
		Parses: c.parses, Hits: c.hits, Shared: c.shared, Entries: len(c.entries), Nodes: c.nodes,
	}
}

func (c *parseCache) setLimits(nodes uint64, entries int) {
	c.mu.Lock()
	c.limitNodes, c.limitEntries = nodes, entries
	c.trim()
	c.mu.Unlock()
}

func (c *parseCache) acquire(key [32]byte) (e *parseEntry, owner bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e = c.entries[key]; e != nil {
		e.refs++
		if e.cached {
			c.order.MoveToFront(e.elem)
			c.hits++
		} else {
			c.shared++
		}
		return e, false
	}
	e = &parseEntry{key: key, ready: make(chan struct{})}
	e.refs++
	c.entries[key] = e
	c.parses++
	return e, true
}

func (c *parseCache) complete(e *parseEntry, tree *sitter.Tree, nodes uint64, err error) {
	c.mu.Lock()
	delete(c.entries, e.key)
	e.err = err
	if err == nil {
		e.tree, e.nodes = tree, nodes
		c.reserve(e)
	}
	close(e.ready)
	c.mu.Unlock()
}

func (c *parseCache) reserve(e *parseEntry) {
	room := func() bool { return len(c.entries) < c.limitEntries && c.nodes+e.nodes <= c.limitNodes }
	for c.order.Len() > 0 && !room() {
		c.evict(c.order.Back().Value.(*parseEntry))
	}
	if !room() {
		return
	}
	c.entries[e.key] = e
	e.cached = true
	e.elem = c.order.PushFront(e)
	c.nodes += e.nodes
}

func (c *parseCache) trim() {
	for c.order.Len() > 0 && (len(c.entries) > c.limitEntries || c.nodes > c.limitNodes) {
		c.evict(c.order.Back().Value.(*parseEntry))
	}
}

func (c *parseCache) evict(v *parseEntry) {
	c.order.Remove(v.elem)
	delete(c.entries, v.key)
	c.nodes -= v.nodes
	v.cached, v.elem = false, nil
	if v.refs == 0 {
		v.tree.Close()
		v.tree = nil
	}
}

func (c *parseCache) release(e *parseEntry) {
	c.mu.Lock()
	e.refs--
	var tree *sitter.Tree
	if e.refs == 0 && !e.cached && e.tree != nil {
		tree, e.tree = e.tree, nil
	}
	c.mu.Unlock()
	if tree != nil {
		tree.Close()
	}
}

func parseTree(lang Language, src []byte) (*sitter.Tree, error) {
	p, err := acquireParser()
	if err != nil {
		return nil, err
	}
	defer releaseParser(p)
	t := p.Parse(src, nil)
	if t == nil {
		return nil, fmt.Errorf("ast: %s parse cancelled", lang)
	}
	return t, nil
}

func Parse(lang Language, src []byte) (*Tree, error) {
	if lang != Javascript {
		return nil, fmt.Errorf("ast: unsupported language %q", lang)
	}
	c := sharedParseCache
	e, owner := c.acquire(sha256.Sum256(src))
	if owner {
		var nodes uint64
		tree, err := parseTree(lang, src)
		if err == nil {
			nodes = uint64(tree.RootNode().DescendantCount())
		}
		c.complete(e, tree, nodes, err)
	} else {
		<-e.ready
	}
	if e.tree == nil {
		c.release(e)
		return nil, e.err
	}
	t := &Tree{tree: e.tree, src: src, lang: lang, entry: e}
	t.cleanup = runtime.AddCleanup(t, func(entry *parseEntry) { sharedParseCache.release(entry) }, e)
	return t, nil
}

func (t *Tree) Close() {
	if t == nil || t.entry == nil {
		return
	}
	e := t.entry
	t.entry, t.tree = nil, nil
	t.cleanup.Stop()
	sharedParseCache.release(e)
}
