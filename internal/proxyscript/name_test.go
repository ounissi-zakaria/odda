package proxyscript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/errs"
)

func TestInstallAndRemoveRefuseNamesThatLeaveTheScriptsDir(t *testing.T) {
	dataDir := t.TempDir()
	keep := filepath.Join(dataDir, "flows.jsonl")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewManager()
	for _, name := range []string{"..", ".", "", "a/b", `a\b`, "x\x00y"} {
		if _, err := m.Install(dataDir, name, "function request(flow) {}", false); !errs.IsAnticipated(err) || !strings.HasPrefix(err.Error(), "Invalid proxy-script name") {
			t.Errorf("Install(%q) = %v", name, err)
		}
		if _, err := m.Remove(dataDir, name); !errs.IsAnticipated(err) || !strings.HasPrefix(err.Error(), "Invalid proxy-script name") {
			t.Errorf("Remove(%q) = %v", name, err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("a refused name touched the data dir: %v", err)
	}
	if _, err := os.Stat(ScriptsDir(dataDir)); !os.IsNotExist(err) {
		t.Fatalf("a refused name created the scripts dir: %v", err)
	}
	if _, err := m.Install(dataDir, "ok", "function request(flow) {}", false); err != nil {
		t.Fatalf("Install(ok) = %v", err)
	}
	if _, err := m.Remove(dataDir, "ok"); err != nil {
		t.Fatalf("Remove(ok) = %v", err)
	}
}
