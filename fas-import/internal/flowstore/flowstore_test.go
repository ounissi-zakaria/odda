package flowstore_test

import (
	"os"
	"path/filepath"
	"testing"

	"odda-fas/internal/flowstore"
)

func writeFlowFixture(t *testing.T) (root, dataDir string) {
	t.Helper()
	root = t.TempDir()
	dataDir = filepath.Join(root, ".odda")
	flowsDir := filepath.Join(dataDir, "flows")
	if err := os.MkdirAll(filepath.Join(flowsDir, "00001"), 0o755); err != nil {
		t.Fatal(err)
	}
	index := `{"id":"00001","method":"GET","scheme":"https","host":"example.com","port":443,"path":"/app?id=5","browser_id":"a","status_code":200,"total_duration_ms":123.5,"body_file":"flows/00001/response_body.html","body_sha256":"abc","error":null}
{"id":"00002","method":"GET","scheme":"https","host":"down.example.com","port":443,"path":"/x","browser_id":null,"status_code":0,"total_duration_ms":null,"body_file":null,"body_sha256":null,"error":"upstream connection failed"}
{"id":"00003","method":"GET","scheme":"https","host":"ws.example.com","port":443,"path":"/w","browser_id":null,"status_code":101,"total_duration_ms":null,"body_file":null,"body_sha256":null,"error":null,"ws":true}
`
	if err := os.WriteFile(filepath.Join(flowsDir, "flows.jsonl"), []byte(index), 0o644); err != nil {
		t.Fatal(err)
	}
	request := "GET /app?id=5 HTTP/1.1\r\nHost: example.com\r\nUser-Agent: test\r\n\r\n"
	if err := os.WriteFile(filepath.Join(flowsDir, "00001", "request"), []byte(request), 0o444); err != nil {
		t.Fatal(err)
	}
	headers := "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: 57\r\n\r\n"
	if err := os.WriteFile(filepath.Join(flowsDir, "00001", "response_headers"), []byte(headers), 0o444); err != nil {
		t.Fatal(err)
	}
	body := "<html><a href='/x?a=1&b=2'>x</a><input name='user'></html>"
	if err := os.WriteFile(filepath.Join(flowsDir, "00001", "response_body.html"), []byte(body), 0o444); err != nil {
		t.Fatal(err)
	}
	return root, dataDir
}

func TestRecordsParseFromIndex(t *testing.T) {
	_, dataDir := writeFlowFixture(t)
	recs, err := flowstore.NewReader(dataDir).Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("want 3 records, got %d", len(recs))
	}
	first := recs[0]
	if first.ID != "00001" || first.Method != "GET" || first.Host != "example.com" || first.Path != "/app?id=5" {
		t.Fatalf("record fields wrong: %+v", first)
	}
	if first.StatusCode != 200 {
		t.Fatalf("status code = %d", first.StatusCode)
	}
	if first.BrowserID == nil || *first.BrowserID != "a" {
		t.Fatalf("browser_id = %v", first.BrowserID)
	}
	if first.BodyFile != "flows/00001/response_body.html" {
		t.Fatalf("body_file = %q", first.BodyFile)
	}
	if first.HasError() || first.WS {
		t.Fatal("first record must be neither error nor ws")
	}
}

func TestErrorAndWSRecordsFlagged(t *testing.T) {
	_, dataDir := writeFlowFixture(t)
	recs, err := flowstore.NewReader(dataDir).Records()
	if err != nil {
		t.Fatal(err)
	}
	if !recs[1].HasError() {
		t.Fatal("second record must be an error record")
	}
	if recs[2].WS != true {
		t.Fatal("third record must be ws")
	}
}

func TestReadFlowLoadsRequestHeadersBody(t *testing.T) {
	_, dataDir := writeFlowFixture(t)
	reader := flowstore.NewReader(dataDir)
	recs, err := reader.Records()
	if err != nil {
		t.Fatal(err)
	}
	flow, err := reader.ReadFlow(recs[0])
	if err != nil {
		t.Fatal(err)
	}
	wantReq := "GET /app?id=5 HTTP/1.1\r\nHost: example.com\r\nUser-Agent: test\r\n\r\n"
	if string(flow.Request) != wantReq {
		t.Fatalf("request bytes = %q", flow.Request)
	}
	if flow.ContentType != "text/html" {
		t.Fatalf("content type = %q", flow.ContentType)
	}
	wantHeaders := "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: 57\r\n\r\n"
	if string(flow.ResponseHeaders) != wantHeaders {
		t.Fatalf("response headers bytes = %q", flow.ResponseHeaders)
	}
	wantBody := "<html><a href='/x?a=1&b=2'>x</a><input name='user'></html>"
	if string(flow.Body) != wantBody {
		t.Fatalf("body = %q", flow.Body)
	}
}

func TestReadFlowOnMissingDirErrors(t *testing.T) {
	_, dataDir := writeFlowFixture(t)
	reader := flowstore.NewReader(dataDir)
	recs, err := reader.Records()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadFlow(recs[1]); err == nil {
		t.Fatal("expected error reading flow with no stored dir")
	}
}

func TestProjectDataDirIsCwdDotOdda(t *testing.T) {
	root, _ := writeFlowFixture(t)
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	got := flowstore.ProjectDataDir()
	if got != filepath.Join(root, ".odda") {
		t.Fatalf("ProjectDataDir() = %q", got)
	}
}
