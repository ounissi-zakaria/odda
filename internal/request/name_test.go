package request

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/errs"
)

func TestNewAndCloneRefuseNamesThatLeaveTheRequestsDir(t *testing.T) {
	w := newWriter(t)
	keep := filepath.Join(w.DataDir, "flows.jsonl")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(w, "saved", "example.test", "https", nil, nil, false); err != nil {
		t.Fatal(err)
	}
	refused := func(err error) bool {
		return errs.IsAnticipated(err) && strings.HasPrefix(err.Error(), "Invalid request name")
	}
	for _, name := range []string{"..", ".", "", "a/b", `a\b`, "x\x00y"} {
		if _, err := New(w, name, "example.test", "https", nil, nil, true); !refused(err) {
			t.Errorf("New(%q) = %v", name, err)
		}
		if _, err := Clone(w, "00001", name, true); !refused(err) {
			t.Errorf("Clone(%q) = %v", name, err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("a refused name touched the data dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.DataDir, requestsDirName, "saved")); err != nil {
		t.Fatalf("the saved request was lost: %v", err)
	}
}
