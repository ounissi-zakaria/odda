package pyjson

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Pair is one key/value entry of an Obj.
type Pair struct {
	Key   string
	Value any
}

// Obj is a JSON object that marshals its pairs in order, the way a Python
// dict serializes.
type Obj []Pair

// Marshal renders v the way Python's json.dumps(v, ensure_ascii=False)
// does: ", " and ": " separators, raw non-ASCII, and no HTML escaping.
func Marshal(v any) ([]byte, error) {
	var b strings.Builder
	if err := encode(&b, v); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

// MarshalLine is Marshal plus the trailing newline every JSONL file carries.
func MarshalLine(v any) ([]byte, error) {
	b, err := Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func encode(b *strings.Builder, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case Obj:
		b.WriteByte('{')
		for i, p := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			encodeString(b, p.Key)
			b.WriteString(": ")
			if err := encode(b, p.Value); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case []any:
		encodeSlice(b, x)
	case []string:
		items := make([]any, len(x))
		for i, s := range x {
			items[i] = s
		}
		encodeSlice(b, items)
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		items := make(Obj, 0, len(x))
		for _, k := range keys {
			items = append(items, Pair{Key: k, Value: x[k]})
		}
		return encode(b, items)
	case string:
		encodeString(b, x)
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case uint64:
		b.WriteString(strconv.FormatUint(x, 10))
	case float64:
		b.WriteString(FormatFloat(x))
	default:
		return fmt.Errorf("pyjson: unsupported type %T", v)
	}
	return nil
}

func encodeSlice(b *strings.Builder, items []any) {
	b.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		_ = encode(b, item)
	}
	b.WriteByte(']')
}

// FormatFloat renders f like Python's repr of a float: fixed notation while
// the decimal point sits within (-4, 16], scientific outside.
func FormatFloat(f float64) string {
	if f != f || f > maxFloat || f < -maxFloat {
		return "null"
	}
	shortest := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, expText, _ := strings.Cut(shortest, "e")
	exp, _ := strconv.Atoi(expText)
	if exp <= -5 || exp >= 16 {
		sign := "+"
		if exp < 0 {
			sign = "-"
			exp = -exp
		}
		return mantissa + "e" + sign + fmt.Sprintf("%02d", exp)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

const maxFloat = 1.7976931348623157e308

func encodeString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch c {
			case '"':
				b.WriteString("\\\"")
			case '\\':
				b.WriteString("\\\\")
			case '\n':
				b.WriteString("\\n")
			case '\r':
				b.WriteString("\\r")
			case '\t':
				b.WriteString("\\t")
			case '\b':
				b.WriteString("\\b")
			case '\f':
				b.WriteString("\\f")
			default:
				if c < 0x20 {
					b.WriteString(fmt.Sprintf("\\u%04x", c))
				} else {
					b.WriteByte(c)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteString(fmt.Sprintf("\\u%04x", r))
			i++
			continue
		}
		b.WriteString(s[i : i+size])
		i += size
	}
	b.WriteByte('"')
}
