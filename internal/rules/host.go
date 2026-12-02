// See ADR-0049.
package rules

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/dop251/goja"

	"github.com/ounissi-zakaria/odda/internal/scanner"
)

var (
	reEscapeSpecial = regexp.MustCompile(`[(){}\[\]?*+\-|^$\\.&~# \t\n\r\v\f]`)
	base64Alphabet  = regexp.MustCompile(`^[A-Za-z0-9+/]*={0,2}$`)
)

func (e *env) installHost() {
	rt := e.rt
	sev := rt.NewObject()
	for _, level := range []scanner.Severity{scanner.Info, scanner.Low, scanner.Medium, scanner.High, scanner.Critical} {
		sev.Set(strings.ToUpper(string(level)), string(level))
	}
	if freeze, ok := goja.AssertFunction(rt.Get("Object").(*goja.Object).Get("freeze")); ok {
		freeze(goja.Undefined(), sev)
	}
	rt.Set("Severity", sev)
	rt.Set("compile_pattern", e.compilePattern)
	rt.Set("passes_literal_gates", e.passesLiteralGates)
	rt.Set("sha1", e.sha1)
	rt.Set("sha256", e.sha256)
	rt.Set("read_dataset", e.readDataset)
	rt.Set("b64decode", e.b64decode)
	rt.Set("inflate", e.inflate)
	rt.Set("unquote", e.unquote)
	rt.Set("escape_re", e.escapeRe)
	logObj := rt.NewObject()
	for _, level := range []string{"debug", "info", "warn", "error"} {
		logObj.Set(level, func(call goja.FunctionCall) goja.Value {
			logger.Printf("%s rule slot '%s': %s", strings.ToUpper(level), e.slot.name, e.joinArgs(call.Arguments))
			return goja.Undefined()
		})
	}
	rt.Set("log", logObj)
}

func (e *env) joinArgs(args []goja.Value) string {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if o, ok := a.(*goja.Object); ok {
			if fn, ok := goja.AssertFunction(e.rt.Get("JSON").(*goja.Object).Get("stringify")); ok {
				if r, err := fn(goja.Undefined(), o); err == nil && r != nil {
					parts = append(parts, r.String())
					continue
				}
			}
		}
		parts = append(parts, a.String())
	}
	return strings.Join(parts, " ")
}

func (e *env) throw(name, msg string) {
	obj := e.rt.NewObject()
	obj.Set("name", name)
	obj.Set("message", msg)
	panic(e.rt.ToValue(obj))
}

func (e *env) typeError(msg string) { e.throw("TypeError", msg) }

func asString(v goja.Value) (string, bool) {
	switch s := v.(type) {
	case goja.String:
		return s.String(), true
	case *goja.Object:
		if s.ClassName() == "String" {
			return s.String(), true
		}
	}
	return "", false
}

func (e *env) bytesFrom(v goja.Value) ([]byte, bool) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, false
	}
	if o, ok := v.(*goja.Object); ok {
		if buf, ok := o.Get("buffer").Export().(*goja.ArrayBuffer); ok {
			off, n := int(o.Get("byteOffset").ToInteger()), int(o.Get("byteLength").ToInteger())
			return buf.Bytes()[off : off+n], true
		}
	}
	var b []byte
	if err := e.rt.ExportTo(v, &b); err == nil {
		return b, true
	}
	if s, ok := asString(v); ok {
		return []byte(s), true
	}
	return nil, false
}

func (e *env) uint8Array(b []byte) goja.Value {
	arr, err := e.rt.New(e.rt.Get("Uint8Array"), e.rt.ToValue(e.rt.NewArrayBuffer(b)))
	if err != nil {
		panic(e.rt.NewGoError(err))
	}
	return arr
}

func (e *env) compilePattern(call goja.FunctionCall) goja.Value {
	src, ok := asString(call.Argument(0))
	if !ok {
		e.typeError("compile_pattern: expected a pattern string")
	}
	if flags, ok := asString(call.Argument(1)); ok && flags != "" {
		for _, f := range flags {
			if !strings.ContainsRune("imsx", f) {
				e.throw("ValueError", fmt.Sprintf("compile_pattern: unknown flag %q", f))
			}
		}
		src = "(?" + flags + ")" + src
	}
	p, err := scanner.CompilePattern(src)
	if err != nil {
		e.throw("re.error", err.Error())
	}
	return e.wrapPattern(p)
}

func (e *env) wrapPattern(p *scanner.Pattern) *goja.Object {
	o := e.rt.NewObject()
	e.pats[o] = p
	o.Set("source", p.Source)
	names := p.GroupNames()
	groups := make([]any, len(names))
	for i, n := range names {
		groups[i] = e.rt.ToValue(n)
	}
	o.Set("group_names", e.rt.NewArray(groups...))
	o.Set("search", func(call goja.FunctionCall) goja.Value {
		text, ok := asString(call.Argument(0))
		if !ok {
			e.typeError("search: expected a string")
		}
		m, err := p.Search(text)
		if err != nil {
			panic(e.rt.NewGoError(err))
		}
		if m == nil {
			return goja.Null()
		}
		return e.wrapMatch(m)
	})
	o.Set("match", func(call goja.FunctionCall) goja.Value {
		text, pos, ok := e.textPos(call)
		if !ok {
			e.typeError("match: expected (string, position)")
		}
		m, err := p.Match(text, pos)
		if err != nil {
			panic(e.rt.NewGoError(err))
		}
		if m == nil {
			return goja.Null()
		}
		return e.wrapMatch(m)
	})
	o.Set("find_all", func(call goja.FunctionCall) goja.Value {
		text, ok := asString(call.Argument(0))
		if !ok {
			e.typeError("find_all: expected a string")
		}
		spans, err := p.FindAll(text)
		if err != nil {
			panic(e.rt.NewGoError(err))
		}
		out := make([]any, 0, len(spans))
		for _, span := range spans {
			m, err := p.Match(text, span.Start)
			if err != nil {
				panic(e.rt.NewGoError(err))
			}
			if m != nil {
				out = append(out, e.wrapMatch(m))
			}
		}
		return e.rt.NewArray(out...)
	})
	return o
}

func (e *env) textPos(call goja.FunctionCall) (string, int, bool) {
	text, ok := asString(call.Argument(0))
	if !ok {
		return "", 0, false
	}
	pos := 0
	arg := call.Argument(1)
	if arg != nil && !goja.IsUndefined(arg) && !goja.IsNull(arg) {
		var f float64
		if err := e.rt.ExportTo(arg, &f); err != nil {
			return "", 0, false
		}
		pos = int(f)
	}
	return text, pos, true
}

func (e *env) wrapMatch(m *scanner.PatternMatch) *goja.Object {
	o := e.rt.NewObject()
	o.Set("index", m.Start())
	o.Set("text", m.Text())
	o.Set("start", func(goja.FunctionCall) goja.Value { return e.rt.ToValue(m.Start()) })
	o.Set("end", func(goja.FunctionCall) goja.Value { return e.rt.ToValue(m.End()) })
	o.Set("span", func(goja.FunctionCall) goja.Value {
		pair := e.rt.NewArray(2)
		pair.Set("0", m.Start())
		pair.Set("1", m.End())
		return pair
	})
	o.Set("group", func(call goja.FunctionCall) goja.Value {
		var value string
		var ok bool
		switch arg := call.Argument(0).(type) {
		case goja.String:
			value, ok = m.GroupByName(arg.String())
		default:
			var f float64
			if err := e.rt.ExportTo(arg, &f); err != nil {
				e.typeError("group: expected a name or a number")
			}
			value, ok = m.GroupByNumber(int(f))
		}
		if !ok {
			return goja.Null()
		}
		return e.rt.ToValue(value)
	})
	return o
}

func (e *env) passesLiteralGates(call goja.FunctionCall) goja.Value {
	var p *scanner.Pattern
	switch arg := call.Argument(0).(type) {
	case *goja.Object:
		p = e.pats[arg]
	case goja.String:
		src := arg.String()
		if p = e.srcPats[src]; p == nil {
			compiled, err := scanner.CompilePattern(src)
			if err != nil {
				e.throw("re.error", err.Error())
			}
			p = compiled
			e.srcPats[src] = p
		}
	}
	if p == nil {
		e.typeError("passes_literal_gates: expected a pattern from compile_pattern()")
	}
	text, ok := asString(call.Argument(1))
	if !ok {
		e.typeError("passes_literal_gates: expected a string to scan")
	}
	return e.rt.ToValue(p.PassesGates(text))
}

func (e *env) sha1(call goja.FunctionCall) goja.Value {
	b, ok := e.bytesFrom(call.Argument(0))
	if !ok {
		e.typeError("sha1: expected bytes (Uint8Array)")
	}
	sum := sha1.Sum(b)
	return e.rt.ToValue(hex.EncodeToString(sum[:]))
}

func (e *env) sha256(call goja.FunctionCall) goja.Value {
	b, ok := e.bytesFrom(call.Argument(0))
	if !ok {
		e.typeError("sha256: expected bytes (Uint8Array)")
	}
	sum := sha256.Sum256(b)
	return e.rt.ToValue(hex.EncodeToString(sum[:]))
}

func (e *env) readDataset(call goja.FunctionCall) goja.Value {
	name, ok := asString(call.Argument(0))
	if !ok || name == "" {
		e.typeError("read_dataset: expected a file name")
	}
	clean, inside := slotRelative(name)
	if !inside {
		if filepath.IsAbs(name) {
			e.throw("Error", fmt.Sprintf("read_dataset: '%s' must be a relative path inside the slot", name))
		}
		e.throw("Error", fmt.Sprintf("read_dataset: '%s' escapes the slot directory", name))
	}
	if e.loading {
		e.slot.datasets = append(e.slot.datasets, clean)
	}
	path := filepath.Join(e.slot.Dir(), clean)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			e.throw("FileNotFoundError", fmt.Sprintf("no such file or directory: '%s'", path))
		}
		e.throw("OSError", err.Error())
	}
	if !utf8.Valid(data) {
		e.throw("UnicodeDecodeError", fmt.Sprintf("'utf-8' codec can't decode byte 0x%02x in '%s': invalid start byte", firstInvalidByte(data), name))
	}
	return e.rt.ToValue(string(data))
}

func firstInvalidByte(b []byte) byte {
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size == 1 {
			return b[i]
		}
		i += size
	}
	return 0
}

func (e *env) b64decode(call goja.FunctionCall) goja.Value {
	var b []byte
	switch arg := call.Argument(0).(type) {
	case goja.String:
		b = []byte(arg.String())
	default:
		var ok bool
		if b, ok = e.bytesFrom(arg); !ok {
			e.typeError("b64decode: expected a string or bytes")
		}
	}
	if !base64Alphabet.Match(b) {
		e.throw("binascii.Error", "Only base64 data is allowed")
	}
	out, err := base64.StdEncoding.DecodeString(string(b))
	if err != nil {
		e.throw("binascii.Error", "Incorrect padding")
	}
	return e.uint8Array(out)
}

func (e *env) inflate(call goja.FunctionCall) goja.Value {
	b, ok := e.bytesFrom(call.Argument(0))
	if !ok {
		e.typeError("inflate: expected bytes (Uint8Array)")
	}
	var reader io.ReadCloser
	var err error
	switch {
	case len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b:
		reader, err = gzip.NewReader(bytes.NewReader(b))
	case len(b) >= 2 && b[0]&0x0f == 8 && b[0]>>4 <= 7 && (uint16(b[0])<<8|uint16(b[1]))%31 == 0:
		reader, err = zlib.NewReader(bytes.NewReader(b))
	default:
		reader = flate.NewReader(bytes.NewReader(b))
	}
	if err != nil {
		e.throw("zlib.error", err.Error())
	}
	defer reader.Close()
	out, err := io.ReadAll(reader)
	if err != nil {
		e.throw("zlib.error", err.Error())
	}
	return e.uint8Array(out)
}

func (e *env) unquote(call goja.FunctionCall) goja.Value {
	s, ok := asString(call.Argument(0))
	if !ok {
		e.typeError("unquote: expected a string")
	}
	return e.rt.ToValue(Unquote(s))
}

func Unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var out strings.Builder
	var bits []byte
	flush := func() {
		if len(bits) > 0 {
			out.WriteString(scanner.DecodeUTF8(bits))
			bits = bits[:0]
		}
	}
	for i := 0; i < len(s); {
		if s[i] != '%' {
			flush()
			out.WriteByte(s[i])
			i++
			continue
		}
		if i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]) {
			bits = append(bits, hexDigit(s[i+1])<<4|hexDigit(s[i+2]))
			i += 3
			continue
		}
		flush()
		out.WriteByte('%')
		i++
	}
	flush()
	return out.String()
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func hexDigit(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

func (e *env) escapeRe(call goja.FunctionCall) goja.Value {
	s, ok := asString(call.Argument(0))
	if !ok {
		e.typeError("escape_re: expected a string")
	}
	return e.rt.ToValue(reEscapeSpecial.ReplaceAllString(s, `\${0}`))
}
