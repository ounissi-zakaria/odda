package watcher_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"odda-fas/internal/store"
	"odda-fas/internal/watcher"
)

type fixture struct {
	root    string
	dataDir string
	fasDir  string
	index   string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, ".odda")
	fasDir := filepath.Join(dataDir, "fas")
	flowsDir := filepath.Join(dataDir, "flows")
	for _, d := range []string{flowsDir, fasDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &fixture{root: root, dataDir: dataDir, fasDir: fasDir, index: filepath.Join(flowsDir, "flows.jsonl")}
}

func (f *fixture) appendIndex(t *testing.T, line string) {
	t.Helper()
	fh, err := os.OpenFile(f.index, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) writeFlowDir(t *testing.T, id, request, headers, body string) {
	t.Helper()
	dir := filepath.Join(f.dataDir, "flows", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"request": request, "response_headers": headers, "response_body.html": body}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o444); err != nil {
			t.Fatal(err)
		}
	}
}

const goodRequest = "GET /list?sort=asc HTTP/1.1\r\nHost: b.example.com\r\n\r\n"
const goodHeaders = "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\n\r\n"
const goodBody = `<html><a href="/x?pageSize=2">PaymentStatus AKIAIOSFODNN7EXAMPLE</a></html>`

func (f *fixture) appendGoodFlow(t *testing.T, id, host string) {
	t.Helper()
	// odda's real write order: flow-dir files durable before the index
	// line lands (ADR-0034 there), so the fixture writes the dir first.
	f.writeFlowDir(t, id, goodRequest, goodHeaders, goodBody)
	f.appendIndex(t, `{"id":"`+id+`","method":"GET","scheme":"http","host":"`+host+
		`","port":80,"path":"/list?sort=asc","browser_id":null,"status_code":200,`+
		`"body_file":"flows/`+id+`/response_body.html","body_sha256":"x","error":null}`)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func start(t *testing.T, fx *fixture) (*store.Store, *watcher.Watcher, context.CancelFunc) {
	t.Helper()
	st, err := store.New(fx.fasDir)
	if err != nil {
		t.Fatal(err)
	}
	w := watcher.New(fx.dataDir, st, watcher.Options{PollInterval: 10 * time.Millisecond, LockRetry: 20 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	go w.Run(ctx)
	t.Cleanup(cancel)
	// the baseline is the index size at watcher start: don't append
	// anything until it is recorded, or a fast fixture wins the race.
	select {
	case <-w.Started():
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not start")
	}
	return st, w, cancel
}

func TestWatcherIngestsAppendedFlowsAndSkipsBaseline(t *testing.T) {
	fx := newFixture(t)
	fx.appendIndex(t, `{"id":"00001","method":"GET","scheme":"http","host":"a.example.com","port":80,`+
		`"path":"/pre?id=7","browser_id":null,"status_code":200,`+
		`"body_file":"flows/00001/response_body.html","body_sha256":"x","error":null}`)
	fx.writeFlowDir(t, "00001", "GET /pre?id=7 HTTP/1.1\r\nHost: a.example.com\r\n\r\n",
		goodHeaders, "<html>PreBaselineWord</html>")

	st, _, _ := start(t, fx)

	fx.appendGoodFlow(t, "00002", "b.example.com")

	waitFor(t, "flow 00002 ingested", func() bool {
		cands, _ := st.CandidatesForHost("b.example.com")
		return len(cands) >= 2 // sort from the request, pageSize from the href query
	})
	cands, _ := st.CandidatesForHost("b.example.com")
	if !sliceHas(cands, "sort") || !sliceHas(cands, "pageSize") {
		t.Fatalf("candidates = %v", cands)
	}

	// baseline: flow 00001 landed before the watcher started and must
	// never be harvested.
	preCands, _ := st.CandidatesForHost("a.example.com")
	if len(preCands) != 0 {
		t.Fatalf("pre-baseline flow was ingested: %v", preCands)
	}
}

func TestWatcherHarvestsAllFourKinds(t *testing.T) {
	fx := newFixture(t)
	start(t, fx)
	fx.appendGoodFlow(t, "00002", "b.example.com")

	waitFor(t, "all four kinds harvested", func() bool {
		return jsonlHas(t, filepath.Join(fx.fasDir, "links.jsonl"), "/x?pageSize=2") &&
			jsonlHas(t, filepath.Join(fx.fasDir, "words.jsonl"), "PaymentStatus") &&
			jsonlHas(t, filepath.Join(fx.fasDir, "candidates.jsonl"), "sort") &&
			jsonlHas(t, filepath.Join(fx.fasDir, "secrets.jsonl"), "AKIAIOSFODNN7EXAMPLE")
	})
}

func TestWatcherSkipsErrorAndWSFlows(t *testing.T) {
	fx := newFixture(t)
	st, _, _ := start(t, fx)
	fx.appendIndex(t, `{"id":"00002","method":"GET","scheme":"http","host":"err.example.com","port":80,`+
		`"path":"/e","browser_id":null,"status_code":0,"body_file":null,"body_sha256":null,`+
		`"error":"upstream failed"}`)
	fx.appendIndex(t, `{"id":"00003","method":"GET","scheme":"http","host":"ws.example.com","port":80,`+
		`"path":"/w","browser_id":null,"status_code":101,"body_file":null,"body_sha256":null,`+
		`"error":null,"ws":true}`)
	fx.appendGoodFlow(t, "00004", "b.example.com")

	waitFor(t, "good flow ingested", func() bool {
		cands, _ := st.CandidatesForHost("b.example.com")
		return len(cands) > 0
	})
	if cands, _ := st.CandidatesForHost("err.example.com"); len(cands) != 0 {
		t.Fatalf("error flow was ingested: %v", cands)
	}
	if cands, _ := st.CandidatesForHost("ws.example.com"); len(cands) != 0 {
		t.Fatalf("ws flow was ingested: %v", cands)
	}
}

func TestWatcherWaitsForCompleteLines(t *testing.T) {
	fx := newFixture(t)
	st, _, _ := start(t, fx)

	fh, err := os.OpenFile(fx.index, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(`{"id":"00002","method":"GET","scheme":"http","host":"b.example.com"`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if cands, _ := st.CandidatesForHost("b.example.com"); len(cands) != 0 {
		t.Fatal("partial line was ingested")
	}
	fx.writeFlowDir(t, "00002", goodRequest, goodHeaders, goodBody)
	if _, err := fh.WriteString(`,"port":80,"path":"/list?sort=asc","browser_id":null,` +
		`"status_code":200,"body_file":"flows/00002/response_body.html",` +
		`"body_sha256":"x","error":null}` + "\n"); err != nil {
		t.Fatal(err)
	}
	fh.Close()
	waitFor(t, "completed line ingested", func() bool {
		cands, _ := st.CandidatesForHost("b.example.com")
		return len(cands) > 0
	})
}

func TestWatcherDefersWhenLockHeld(t *testing.T) {
	fx := newFixture(t)
	lockFH, err := os.OpenFile(filepath.Join(fx.fasDir, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lockFH.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	st, _, _ := start(t, fx)
	fx.appendGoodFlow(t, "00002", "b.example.com")
	time.Sleep(150 * time.Millisecond)
	if cands, _ := st.CandidatesForHost("b.example.com"); len(cands) != 0 {
		t.Fatal("ingested while another ingester holds the lock")
	}

	if err := syscall.Flock(int(lockFH.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	lockFH.Close()
	waitFor(t, "ingestion after lock release", func() bool {
		cands, _ := st.CandidatesForHost("b.example.com")
		return len(cands) > 0
	})
}

func TestWatcherDoesNotReingestWhenIndexRecreatedSmaller(t *testing.T) {
	fx := newFixture(t)
	fx.appendGoodFlow(t, "00002", "b.example.com") // pre-baseline
	st, _, _ := start(t, fx)

	// odda's index recreated smaller (a fresh flows.jsonl): the
	// pre-recreate content is not this session's to harvest — the
	// baseline jumps to the new end.
	short := `{"id":"00005","method":"GET","scheme":"http","host":"c.example.com","port":80,"path":"/c","browser_id":null,"status_code":200,"body_file":null,"body_sha256":null,"error":null}` + "\n"
	if err := os.WriteFile(fx.index, []byte(short), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if cands, _ := st.CandidatesForHost("c.example.com"); len(cands) != 0 {
		t.Fatal("content inside the recreated index was ingested")
	}

	fx.appendGoodFlow(t, "00006", "b.example.com")
	waitFor(t, "post-recreate flow ingested", func() bool {
		cands, _ := st.CandidatesForHost("b.example.com")
		return sliceHas(cands, "sort")
	})
	if cands, _ := st.CandidatesForHost("c.example.com"); len(cands) != 0 {
		t.Fatalf("recreated-index flow ingested after all: %v", cands)
	}
}

func TestWatcherSkipsBinaryBodies(t *testing.T) {
	fx := newFixture(t)
	st, _, _ := start(t, fx)
	request := "GET /bin?mode=fast HTTP/1.1\r\nHost: bin.example.com\r\n\r\n"
	headers := "HTTP/1.1 200 OK\r\nContent-Type: image/png\r\n\r\n"
	body := "\x89PNG\r\n\x1a\nAKIAIOSFODNN7EXAMPLE BinOnlyWord"
	fx.writeFlowDir(t, "00009", request, headers, body)
	fx.appendIndex(t, `{"id":"00009","method":"GET","scheme":"http","host":"bin.example.com","port":80,`+
		`"path":"/bin?mode=fast","browser_id":null,"status_code":200,`+
		`"body_file":"flows/00009/response_body.html","body_sha256":"x","error":null}`)

	waitFor(t, "request-side candidates ingested", func() bool {
		cands, _ := st.CandidatesForHost("bin.example.com")
		return sliceHas(cands, "mode")
	})
	// the binary body must contribute nothing
	if jsonlHas(t, filepath.Join(fx.fasDir, "secrets.jsonl"), "AKIAIOSFODNN7EXAMPLE") {
		t.Fatal("secret harvested from a binary body")
	}
	if jsonlHas(t, filepath.Join(fx.fasDir, "words.jsonl"), "BinOnlyWord") {
		t.Fatal("word harvested from a binary body")
	}
}

func sliceHas(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

func readJSONLField(t *testing.T, path, field string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return scanJSONLField(t, path, data, field)
}

// jsonlHas reports whether a store file exists yet and already holds
// the wanted value in the given field; missing files are false, not
// fatal — the watcher may not have reached that artifact yet.
func jsonlHas(t *testing.T, path, want string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, v := range scanJSONLField(t, path, data, "value") {
		if v == want {
			return true
		}
	}
	return false
}

func scanJSONLField(t *testing.T, path string, data []byte, field string) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		var obj map[string]any
		if err := json.Unmarshal(sc.Bytes(), &obj); err != nil {
			t.Fatalf("bad line in %s: %v", path, err)
		}
		if v, ok := obj[field].(string); ok {
			out = append(out, v)
		}
	}
	return out
}
