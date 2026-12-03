package ast

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func isolateParseCache(t *testing.T) {
	t.Helper()
	c := sharedParseCache
	c.mu.Lock()
	nodes, entries := c.limitNodes, c.limitEntries
	c.mu.Unlock()
	c.setLimits(0, 0)
	c.setLimits(nodes, entries)
}

func cacheLimits(t *testing.T, nodes uint64, entries int) {
	t.Helper()
	c := sharedParseCache
	c.mu.Lock()
	prevNodes, prevEntries := c.limitNodes, c.limitEntries
	c.mu.Unlock()
	c.setLimits(nodes, entries)
	t.Cleanup(func() { c.setLimits(prevNodes, prevEntries) })
}

func TestParseSharesOneTreeBetweenConsumers(t *testing.T) {
	isolateParseCache(t)
	src := []byte(`const config = {version: "1.2.3", onReady: boot};`)
	first, err := Parse(Javascript, src)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	before := ParseCacheStats()
	second, err := Parse(Javascript, src)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	after := ParseCacheStats()
	if after.Parses != before.Parses || after.Hits != before.Hits+1 {
		t.Fatalf("second consumer parsed again: %+v -> %+v", before, after)
	}
	if first.RootNode().Id() != second.RootNode().Id() {
		t.Fatal("two handles do not point at one tree")
	}
	first.Close()
	first.Close()
	matches, err := second.Query(`(pair key: (property_identifier) @k (#eq? @k "version"))`)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || matches[0].Captures[0].Text != "version" {
		t.Fatalf("surviving handle lost its tree: %#v", matches)
	}
}

func TestParseRunsOnceForConcurrentConsumers(t *testing.T) {
	isolateParseCache(t)
	const consumers = 16
	src := []byte(`const config = {version: "1.2.3", onReady: boot};`)
	before := ParseCacheStats()
	start := make(chan struct{})
	var wg sync.WaitGroup
	roots := make([]uintptr, consumers)
	errs := make([]error, consumers)
	for i := range consumers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			tree, err := Parse(Javascript, src)
			if err != nil {
				errs[i] = err
				return
			}
			defer tree.Close()
			if _, err := tree.Query("(pair) @p"); err != nil {
				errs[i] = err
			}
			roots[i] = tree.RootNode().Id()
		}()
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	after := ParseCacheStats()
	if after.Parses != before.Parses+1 || after.Shared+after.Hits != before.Shared+before.Hits+consumers-1 {
		t.Fatalf("concurrent consumers did not share one parse: %+v -> %+v", before, after)
	}
	for _, id := range roots {
		if id != roots[0] {
			t.Fatal("a consumer got a different tree")
		}
	}
}

func TestParseCacheEvictsTheLeastRecentlyUsedEntry(t *testing.T) {
	isolateParseCache(t)
	cacheLimits(t, ^uint64(0), 2)
	a, b, c := []byte("var a = 1;"), []byte("var b = 2;"), []byte("var c = 3;")
	for _, src := range [][]byte{a, b} {
		tree, err := Parse(Javascript, src)
		if err != nil {
			t.Fatal(err)
		}
		tree.Close()
	}
	cacheLimits(t, ^uint64(0), 2)
	again, err := Parse(Javascript, a)
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
	third, err := Parse(Javascript, c)
	if err != nil {
		t.Fatal(err)
	}
	third.Close()
	if got := ParseCacheStats().Entries; got != 2 {
		t.Fatalf("entries = %d, want 2", got)
	}
	before := ParseCacheStats()
	for _, src := range [][]byte{a, c, b} {
		tree, err := Parse(Javascript, src)
		if err != nil {
			t.Fatal(err)
		}
		tree.Close()
	}
	after := ParseCacheStats()
	if after.Hits != before.Hits+2 || after.Parses != before.Parses+1 {
		t.Fatalf("evicted the wrong entry: %+v -> %+v", before, after)
	}
}

func TestHeldTreeOutlivesItsEviction(t *testing.T) {
	isolateParseCache(t)
	cacheLimits(t, ^uint64(0), 1)
	a, b := []byte("const held = {version: \"1.0.0\"};"), []byte("var other = 2;")
	held, err := Parse(Javascript, a)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	id := held.RootNode().Id()
	other, err := Parse(Javascript, b)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if ParseCacheStats().Entries != 1 {
		t.Fatal("the newer tree did not replace the held one in the cache")
	}
	matches, err := held.Query("(pair key: (property_identifier) @k (#eq? @k \"version\"))")
	if err != nil || len(matches) != 1 {
		t.Fatalf("held tree stopped answering after its eviction: %#v %v", matches, err)
	}
	fresh, err := Parse(Javascript, a)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if fresh.RootNode().Id() == id {
		t.Fatal("a source whose entry was evicted was not parsed again")
	}
}

func TestOversizedParseIsSharedWhileInFlightAndNotRetained(t *testing.T) {
	isolateParseCache(t)
	cacheLimits(t, 1, 8)
	const consumers = 8
	src := []byte(strings.Repeat(`const config = {version: "1.2.3", onReady: boot};`, 40000))
	before := ParseCacheStats()
	var wg sync.WaitGroup
	errs := make([]error, consumers)
	start := make(chan struct{})
	for i := range consumers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			tree, err := Parse(Javascript, src)
			if err != nil {
				errs[i] = err
				return
			}
			tree.Close()
		}()
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	after := ParseCacheStats()
	if after.Parses != before.Parses+1 || after.Shared != before.Shared+consumers-1 || after.Entries != 0 {
		t.Fatalf("oversized tree: %+v -> %+v", before, after)
	}
	tree, err := Parse(Javascript, src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if got := ParseCacheStats().Parses; got != after.Parses+1 {
		t.Fatalf("parses = %d, want %d: an oversized tree must not be retained", got, after.Parses+1)
	}
}

func TestJSLinksSharesItsParseWithLaterConsumers(t *testing.T) {
	isolateParseCache(t)
	src := []byte(`fetch("/api/items?id=7"); const home = "https://example.invalid/app";`)
	before := ParseCacheStats()
	links := JSLinks(src)
	if len(links) == 0 {
		t.Fatal("the sample yields no links")
	}
	parsed := ParseCacheStats()
	if parsed.Parses != before.Parses+1 {
		t.Fatalf("JSLinks did not parse: %+v -> %+v", before, parsed)
	}
	tree, err := Parse(Javascript, src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	served := ParseCacheStats()
	if served.Parses != parsed.Parses || served.Hits != parsed.Hits+1 {
		t.Fatalf("a consumer after JSLinks parsed again: %+v -> %+v", parsed, served)
	}
}

func TestParseStatsCountEveryDistinctSource(t *testing.T) {
	isolateParseCache(t)
	before := ParseCacheStats()
	for i := range 3 {
		tree, err := Parse(Javascript, []byte(fmt.Sprintf("var v%d = %d;", i, i)))
		if err != nil {
			t.Fatal(err)
		}
		tree.Close()
	}
	after := ParseCacheStats()
	if after.Parses != before.Parses+3 || after.Hits != before.Hits || after.Entries != 3 || after.Nodes == 0 {
		t.Fatalf("distinct sources: %+v -> %+v", before, after)
	}
}
