package rules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/scanner"
)

const (
	gateChunk         = "var a=1;function f(){return a+1;}\n"
	pythonGateBytes   = 10 * 1024 * 1024
	pythonGateSeconds = 2.76
)

func bigJSBody(size int) []byte {
	return []byte(strings.Repeat(gateChunk, size/len(gateChunk)))
}

type gateBench struct {
	tb      testing.TB
	dataDir string
	s       *scanner.Scanner
	m       *Manager
	count   int
}

func newGateBench(tb testing.TB) *gateBench {
	tb.Helper()
	dataDir := tb.TempDir()
	s := scanner.New(dataDir)
	m := NewManager(tb.TempDir(), dataDir, s)
	for _, name := range loadCorpus(tb).Slots {
		src, path := fixtureSource(tb, name)
		if _, err := m.Install(name, src, path, fixtureAssets(tb, path), "project", false); err != nil {
			tb.Fatalf("install %s: %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	tb.Cleanup(func() {
		cancel()
		<-done
		m.Close()
	})
	return &gateBench{tb: tb, dataDir: dataDir, s: s, m: m}
}

func (g *gateBench) prepare(body []byte) flowstore.Record {
	g.tb.Helper()
	g.count++
	return gateFlow(g.tb, g.dataDir, fmt.Sprintf("big%04d", g.count), append([]byte(fmt.Sprintf("/* %d */\n", g.count)), body...), "application/javascript")
}

func (g *gateBench) measure(rec flowstore.Record) time.Duration {
	start := time.Now()
	g.s.Observe(rec)
	g.s.Flush()
	return time.Since(start)
}

func (g *gateBench) scan(body []byte) (wall, cpu time.Duration) {
	rec := g.prepare(body)
	cpu0 := cpuTime()
	w := g.measure(rec)
	return w, cpuTime() - cpu0
}

func cpuTime() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

func gateFlow(tb testing.TB, dataDir, id string, body []byte, contentType string) flowstore.Record {
	tb.Helper()
	flowDir := filepath.Join(dataDir, "flows", id)
	if err := os.MkdirAll(flowDir, 0o755); err != nil {
		tb.Fatal(err)
	}
	bodyFile := "flows/" + id + "/response_body.txt"
	for path, data := range map[string][]byte{
		filepath.Join(dataDir, bodyFile):           body,
		filepath.Join(flowDir, "request"):          []byte("GET /a.js HTTP/1.1\r\nHost: fixture.local\r\n\r\n"),
		filepath.Join(flowDir, "response_headers"): []byte("HTTP/1.1 200 X\r\nContent-Type: " + contentType + "\r\n\r\n"),
	} {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	sum := sha256.Sum256(body)
	return flowstore.Record{
		ID: id, Method: "GET", Scheme: "http", Host: "fixture.local", Port: 80, Path: "/a.js",
		StatusCode: intPtr(200), TotalDuration: new(float64), BodyFile: strPtr(bodyFile), BodySHA256: strPtr(hex.EncodeToString(sum[:])),
	}
}

func BenchmarkRetireScan10MB(b *testing.B) {
	g := newGateBench(b)
	body := bigJSBody(pythonGateBytes)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		rec := g.prepare(body)
		b.StartTimer()
		g.measure(rec)
	}
}

func TestRetireGate10MB(t *testing.T) {
	if os.Getenv("ODDA_RULES_GATE") == "" {
		t.Skip("set ODDA_RULES_GATE=1 to run the 10 MB retirejs gate")
	}
	g := newGateBench(t)
	body := bigJSBody(pythonGateBytes)
	best, bestCPU := time.Duration(1<<62), time.Duration(1<<62)
	for range 5 {
		wall, cpu := g.scan(body)
		best, bestCPU = min(best, wall), min(bestCPU, cpu)
	}
	t.Logf("10 MiB JS body through the live ruleset: best of 5 wall = %v, cpu = %v (python reference %.2f s, gate %.3f s)",
		best.Round(time.Millisecond), bestCPU.Round(time.Millisecond), pythonGateSeconds, pythonGateSeconds/10)
	if best > time.Duration(pythonGateSeconds/10*float64(time.Second)) {
		t.Fatalf("gate failed: %v exceeds %.3f s (python %.2f s / 10)", best.Round(time.Millisecond), pythonGateSeconds/10, pythonGateSeconds)
	}
}
