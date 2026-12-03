package request

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/paths"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

func requestsDir(w *flowstore.Writer) (string, error) {
	d := filepath.Join(w.DataDir, requestsDirName)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", err
	}
	return d, nil
}

func resolveNameDir(w *flowstore.Writer, name string, force bool) (string, error) {
	if !paths.IsSingleSegment(name) {
		return "", errs.Param("Invalid request name %q: a request name is a single directory name — no '/' or '\\', and not empty, '.', or '..'", name)
	}
	base, err := requestsDir(w)
	if err != nil {
		return "", err
	}
	reqDir := filepath.Join(base, name)
	if _, err := os.Stat(reqDir); err == nil {
		if !force {
			return "", errs.Param("Request '%s' already exists. Use force to overwrite.", name)
		}
		if err := os.RemoveAll(reqDir); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(reqDir, 0o755); err != nil {
		return "", err
	}
	return reqDir, nil
}

// See ADR-0021.
func readMeta(reqDir string) (*EditableMeta, error) {
	data, err := os.ReadFile(filepath.Join(reqDir, metaFilename))
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	meta := &EditableMeta{Scheme: "https", Port: 443, LineTerminator: []byte("\r\n")}
	if v, ok := fields["scheme"]; ok {
		meta.Scheme, _ = v.(string)
	}
	if v, ok := fields["host"]; ok {
		meta.Host, _ = v.(string)
	}
	if v, ok := fields["port"]; ok {
		if n, ok := pyIntValue(v); ok {
			meta.Port = int(n)
		}
	}
	if v, ok := fields["line_terminator"]; ok && v != nil {
		list, isList := v.([]any)
		if !isList {
			return nil, errs.Param("line_terminator must be a list of bytes")
		}
		lt := make([]byte, 0, len(list))
		for _, item := range list {
			n, ok := pyIntValue(item)
			if !ok || n < 0 || n > 255 {
				return nil, errs.Param("line_terminator must be a list of bytes")
			}
			lt = append(lt, byte(n))
		}
		meta.LineTerminator = lt
	}
	return meta, nil
}

func requestReadError(name string, err error) error {
	if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
		return errs.Param("Request '%s' not found", name)
	}
	return err
}

func pyIntValue(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		return n, err == nil
	}
	return 0, false
}

// See ADR-0021.
func writeMeta(reqDir string, meta *EditableMeta) error {
	obj := pyjson.Obj{
		{Key: "scheme", Value: meta.Scheme},
		{Key: "host", Value: meta.Host},
		{Key: "port", Value: meta.Port},
	}
	if string(meta.LineTerminator) != "\r\n" {
		lt := make([]any, len(meta.LineTerminator))
		for i, b := range meta.LineTerminator {
			lt[i] = int(b)
		}
		obj = append(obj, pyjson.Pair{Key: "line_terminator", Value: lt})
	}
	line, err := pyjson.Marshal(obj)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(reqDir, metaFilename), line, 0o644)
}
