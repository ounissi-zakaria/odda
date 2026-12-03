package pyregex

import (
	"regexp"
	"strings"
	"time"

	"github.com/dlclark/regexp2/v2"
)

// See ADR-0052.
const MatchTimeout = 5 * time.Second

type Regexp struct {
	Source    string
	Expr      string
	RE        *regexp.Regexp
	Anch      *regexp.Regexp
	AnchPrev  *regexp.Regexp
	R2        *regexp2.Regexp
	Anch2     *regexp2.Regexp
	AnchPrev2 *regexp2.Regexp
	Behind    bool
}

func Compile(src string, multiline bool) (*Regexp, error) {
	re2Src, r2Src := translate(src)
	expr := re2Src
	opts := []regexp2.CompileOption{}
	if multiline {
		expr = "(?m)" + re2Src
		opts = append(opts, regexp2.Multiline)
	}
	re, reErr := regexp.Compile(expr)
	if reErr == nil {
		anch, _ := regexp.Compile(`\A(?:` + expr + `)`)
		anchPrev, _ := regexp.Compile(`\A(?s:.)(?:` + expr + `)`)
		return &Regexp{Source: src, Expr: expr, RE: re, Anch: anch, AnchPrev: anchPrev}, nil
	}
	r2, err := regexp2.Compile(r2Src, opts...)
	if err != nil {
		return nil, err
	}
	behind := strings.Contains(r2Src, "(?<=") || strings.Contains(r2Src, "(?<!")
	anchor2 := `\A(?:`
	if behind {
		anchor2 = `\G(?:`
	}
	anch2, _ := regexp2.Compile(anchor2+r2Src+`)`, opts...)
	anchPrev2, _ := regexp2.Compile(`\A(?s:.)(?:`+r2Src+`)`, opts...)
	for _, r := range []*regexp2.Regexp{r2, anch2, anchPrev2} {
		if r != nil {
			r.MatchTimeout = MatchTimeout
		}
	}
	return &Regexp{Source: src, Expr: expr, R2: r2, Anch2: anch2, AnchPrev2: anchPrev2, Behind: behind}, nil
}

func (r *Regexp) MatchString(text string) (bool, error) {
	if r.RE != nil {
		return r.RE.MatchString(text), nil
	}
	return r.R2.MatchString(text)
}

func (r *Regexp) String() string { return r.Source }

func translate(src string) (re2, r2 string) {
	var a, b strings.Builder
	a.Grow(len(src))
	b.Grow(len(src))
	inClass := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\\' && i+1 < len(src) {
			if n := src[i+1]; n == 'Z' && !inClass {
				a.WriteString(`\z`)
				b.WriteString(`\z`)
			} else {
				a.WriteByte(c)
				a.WriteByte(n)
				b.WriteByte(c)
				b.WriteByte(n)
			}
			i++
			continue
		}
		if !inClass && c == '(' {
			switch {
			case strings.HasPrefix(src[i:], "(?P<"):
				a.WriteString("(?P<")
				b.WriteString("(?<")
				i += 3
				continue
			case strings.HasPrefix(src[i:], "(?P="):
				end := strings.IndexByte(src[i+4:], ')')
				if end < 0 {
					a.WriteString(src[i:])
					b.WriteString(src[i:])
					return a.String(), b.String()
				}
				a.WriteString(src[i : i+4+end+1])
				b.WriteString(`\k<` + src[i+4:i+4+end] + ">")
				i += 4 + end
				continue
			}
		}
		if c == '[' && !inClass {
			inClass = true
		} else if c == ']' && inClass {
			inClass = false
		}
		a.WriteByte(c)
		b.WriteByte(c)
	}
	return a.String(), b.String()
}
