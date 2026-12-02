package scanner

import (
	"unicode/utf8"
)

// See ADR-0035.
func DecodeUTF8(b []byte) string {
	return string(utf8Replace(b))
}

func utf8Replace(b []byte) []byte {
	valid := true
	for i := 0; i < len(b); {
		if b[i] < utf8.RuneSelf {
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size != 1 {
			i += size
			continue
		}
		valid = false
		break
	}
	if valid {
		return b
	}
	out := make([]byte, 0, len(b)+8)
	for i := 0; i < len(b); {
		if b[i] < utf8.RuneSelf {
			out = append(out, b[i])
			i++
			continue
		}
		if r, size := utf8.DecodeRune(b[i:]); r != utf8.RuneError || size != 1 {
			out = append(out, b[i:i+size]...)
			i += size
			continue
		}
		i += max(subpartLen(b[i:]), 1)
		out = append(out, "\uFFFD"...)
	}
	return out
}

func subpartLen(b []byte) int {
	first := b[0]
	var need int
	var lo, hi byte
	switch {
	case first >= 0xC2 && first <= 0xDF:
		need, lo, hi = 1, 0x80, 0xBF
	case first == 0xE0:
		need, lo, hi = 2, 0xA0, 0xBF
	case first >= 0xE1 && first <= 0xEC, first == 0xEE, first == 0xEF:
		need, lo, hi = 2, 0x80, 0xBF
	case first == 0xED:
		need, lo, hi = 2, 0x80, 0x9F
	case first == 0xF0:
		need, lo, hi = 3, 0x90, 0xBF
	case first >= 0xF1 && first <= 0xF3:
		need, lo, hi = 3, 0x80, 0xBF
	case first == 0xF4:
		need, lo, hi = 3, 0x80, 0x8F
	default:
		return 0
	}
	if len(b) == 1 || b[1] < lo || b[1] > hi {
		return 0
	}
	n := 2
	for n < len(b) && n <= need && b[n] >= 0x80 && b[n] <= 0xBF {
		n++
	}
	return n
}

const offsetStride = 4096

type offsets struct {
	text  string
	ascii bool
	marks []int32
}

func newOffsets(text string) *offsets {
	o := &offsets{text: text}
	o.ascii = isASCII(text)
	if o.ascii {
		return o
	}
	pos, count := 0, int32(0)
	for k := 0; k*offsetStride <= len(text); k++ {
		target := min(k*offsetStride, len(text))
		for pos < target {
			_, size := utf8.DecodeRuneInString(text[pos:])
			pos += size
			count++
		}
		o.marks = append(o.marks, count)
	}
	if pos < len(text) {
		for pos < len(text) {
			_, size := utf8.DecodeRuneInString(text[pos:])
			pos += size
			count++
		}
		o.marks = append(o.marks, count)
	}
	return o
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func (o *offsets) strideStart(k int) int {
	pos := min(k*offsetStride, len(o.text))
	for pos < len(o.text) && !utf8.RuneStart(o.text[pos]) {
		pos++
	}
	return pos
}

func (o *offsets) toRune(b int) int {
	if o.ascii {
		return b
	}
	k := b / offsetStride
	return int(o.marks[k]) + utf8.RuneCountInString(o.text[o.strideStart(k):b])
}

func (o *offsets) toByte(r int) int {
	if o.ascii {
		return r
	}
	lo, hi := 0, len(o.marks)-1
	for lo < hi {
		mid := int(uint(lo+hi+1) >> 1)
		if int(o.marks[mid]) <= r {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	pos := o.strideStart(lo)
	for count := int(o.marks[lo]); count < r; count++ {
		_, size := utf8.DecodeRuneInString(o.text[pos:])
		pos += size
	}
	return pos
}

func clipRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

func foldText(s string) string {
	if isASCII(s) {
		b := []byte(s)
		for i, c := range b {
			if c >= 'A' && c <= 'Z' {
				b[i] = c + 32
			}
		}
		return string(b)
	}
	out := make([]byte, 0, len(s)+8)
	for _, r := range s {
		out = utf8.AppendRune(out, foldRune(r))
	}
	return string(out)
}

func (o *offsets) runeCount() int {
	if o.ascii {
		return len(o.text)
	}
	return int(o.marks[len(o.marks)-1])
}
