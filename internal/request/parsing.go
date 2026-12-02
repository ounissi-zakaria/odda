package request

import (
	"bytes"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
	"regexp"
	"strconv"
	"strings"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/httpx"
)

var clPattern = regexp.MustCompile(`(?im)^(content-length:[ \t\n\x0B\f\r]*)[0-9]+`)

// See ADR-0021.
func parseRequest(data, lt []byte) (*ParsedRequest, error) {
	head, _, body := splitRequest(data, lt)
	lines := headLines(head, lt)
	if len(lines) == 0 || len(lines[0]) == 0 {
		return nil, errs.Param("%s", "Empty request — no request line")
	}
	requestLine := asciiReplace(lines[0])
	parts := strings.SplitN(requestLine, " ", 3)
	if len(parts) < 3 {
		return nil, errs.Param("Invalid request line: %s", pyjson.Repr(requestLine))
	}
	pr := &ParsedRequest{Method: parts[0], Path: parts[1], Version: parts[2], Body: body}
	seenHost := false
	for _, line := range lines[1:] {
		if len(line) == 0 {
			continue
		}
		colon := bytes.IndexByte(line, ':')
		if colon == -1 {
			continue
		}
		name := asciiReplace(line[:colon])
		value := line[colon+1:]
		if len(value) > 0 && value[0] == ' ' {
			value = value[1:]
		}
		valueStr := asciiReplace(value)
		pr.Headers = append(pr.Headers, httpx.Header{Name: name, Value: valueStr})
		switch strings.ToLower(name) {
		case "host":
			if !seenHost {
				pr.HostFromHeader = valueStr
				seenHost = true
			}
		case "content-length":
			pr.HasContentLength = true
		case "transfer-encoding":
			pr.HasTransferEncoding = true
		}
	}
	return pr, nil
}

func splitRequest(data, lt []byte) (head, block, body []byte) {
	block = bytes.Repeat(lt, 2)
	idx := bytes.Index(data, block)
	if idx == -1 && bytes.Equal(lt, crlf) {
		block = []byte("\n\n")
		idx = bytes.Index(data, block)
	}
	if idx == -1 {
		return data, nil, nil
	}
	return data[:idx], block, data[idx+len(block):]
}

func headLines(head, lt []byte) [][]byte {
	if !bytes.Equal(lt, crlf) {
		return bytes.Split(head, lt)
	}
	lines := bytes.Split(head, []byte("\n"))
	for i, line := range lines {
		lines[i] = bytes.TrimSuffix(line, []byte("\r"))
	}
	return lines
}

func fixContentLengthBytes(data, lt []byte) []byte {
	head, block, body := splitRequest(data, lt)
	clValue := strconv.Itoa(len(body))
	terminator := lt
	if len(block) > 0 {
		terminator = block[:len(block)/2]
	}
	var newHead []byte
	if clPattern.Match(head) {
		newHead = clPattern.ReplaceAllFunc(head, func(m []byte) []byte {
			prefix := clPattern.FindSubmatch(m)[1]
			out := make([]byte, 0, len(prefix)+len(clValue))
			return append(append(out, prefix...), clValue...)
		})
	} else if len(body) > 0 {
		newHead = make([]byte, 0, len(head)+len(terminator)+16+len(clValue))
		newHead = append(newHead, head...)
		newHead = append(newHead, terminator...)
		newHead = append(newHead, "Content-Length: "...)
		newHead = append(newHead, clValue...)
	} else {
		newHead = head
	}
	if block == nil {
		return newHead
	}
	out := make([]byte, 0, len(newHead)+len(block)+len(body))
	out = append(out, newHead...)
	out = append(out, block...)
	return append(out, body...)
}

func looksLikeH2(requestBytes []byte) bool {
	head := requestBytes
	if len(head) > 4096 {
		head = head[:4096]
	}
	return bytes.Contains(head, []byte(" HTTP/2")) || bytes.HasPrefix(head, []byte("HTTP/2"))
}

func pyInt(s string, base int) (int64, bool) {
	s = strings.TrimSpace(s)
	neg := false
	if len(s) > 0 && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if base == 16 && len(s) > 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		s = s[2:]
	}
	var digits []byte
	for i := range s {
		c := s[i]
		if c != '_' {
			digits = append(digits, c)
			continue
		}
		if i == 0 || i == len(s)-1 || s[i-1] == '_' {
			return 0, false
		}
	}
	if len(digits) == 0 {
		return 0, false
	}
	v, err := strconv.ParseInt(string(digits), base, 64)
	if err != nil {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}
