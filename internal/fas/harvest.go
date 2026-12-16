package fas

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/httpx"
)

const (
	maxWordLength       = 32
	maxStructuralLength = 128
	binarySniffBytes    = 8192
)

// See ADR-0046.
type key struct {
	name string
	flag string
}

var (
	wordSplitHyphen = regexp.MustCompile(`[^.a-zA-Z0-9_-]+`)
	wordSplitPlain  = regexp.MustCompile(`[^a-zA-Z0-9]+`)
	headerCharRe    = regexp.MustCompile(`[^a-z0-9_-]`)
	scriptKeyRe     = regexp.MustCompile(`"([a-zA-Z0-9_]+)":`)
	absoluteLinkRe  = regexp.MustCompile(`https?://[^\s"'<>\\]+`)
	pathLinkRe      = regexp.MustCompile("(^|[\\s\"'`(=,:;?\\[{])((/[A-Za-z0-9_][A-Za-z0-9_\\-./~]*)(\\?[A-Za-z0-9_\\-./~?&=%]*)?)")
	excludedScheme  = []string{"data:", "javascript:", "mailto:", "tel:", "blob:", "about:", "chrome:", "file:"}
)

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validWord(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= maxWordLength && !isAllDigits(s)
}

func validStructuralKey(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= maxStructuralLength
}

func Words(data []byte) []string {
	text := string(data)
	seen := map[string]bool{}
	var out []string
	add := func(tokens []string) {
		for _, tok := range tokens {
			if !validWord(tok) || seen[tok] {
				continue
			}
			seen[tok] = true
			out = append(out, tok)
		}
	}
	add(wordSplitHyphen.Split(text, -1))
	add(wordSplitPlain.Split(text, -1))
	return out
}

func headWords(rawHead []byte) []string {
	_, headers, err := httpx.ParseHead(flowstore.SplitHead(rawHead))
	if err != nil {
		return nil
	}
	var out []string
	for _, h := range headers {
		out = append(out, Words([]byte(h.Name))...)
	}
	return dedupe(out)
}

func requestWords(rawRequest []byte) []string {
	head := flowstore.SplitHead(rawRequest)
	req, err := httpx.ParseRequestHead(head)
	if err != nil {
		return nil
	}
	var out []string
	out = append(out, Words([]byte(req.Target))...)
	for _, h := range req.Headers {
		out = append(out, Words([]byte(h.Name))...)
	}
	body := rawRequest[len(head):]
	if isTextBody(req.Headers.ContentType(), body) {
		out = append(out, Words(body)...)
	}
	return dedupe(out)
}

func isTextBody(contentType string, body []byte) bool {
	return IsTexty(contentType) && !looksBinary(body)
}

func looksBinary(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > binarySniffBytes {
		sample = sample[:binarySniffBytes]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	ctrl := 0
	for _, b := range sample {
		if (b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' && b != '\v') || b == 0x7f {
			ctrl++
		}
	}
	return ctrl*10 > len(sample)
}

func IsTexty(contentType string) bool {
	contentType = mediaType(contentType)
	if contentType == "" || strings.HasPrefix(contentType, "text/") {
		return true
	}
	if !strings.HasPrefix(contentType, "application/") {
		return false
	}
	return contentType == "application/x-www-form-urlencoded" ||
		contentType == "application/xml" ||
		strings.HasSuffix(contentType, "+xml") ||
		strings.Contains(contentType, "json") ||
		strings.Contains(contentType, "javascript") ||
		strings.Contains(contentType, "ecmascript")
}

func mediaType(contentType string) string {
	mime := contentType
	if i := strings.IndexByte(mime, ';'); i >= 0 {
		mime = mime[:i]
	}
	return strings.ToLower(strings.TrimSpace(mime))
}

func isJSONType(contentType string) bool {
	return contentType == "application/json" || strings.HasSuffix(contentType, "+json")
}

func isJSContentType(contentType string) bool {
	return strings.HasSuffix(contentType, "/javascript") ||
		contentType == "application/x-javascript" ||
		strings.HasSuffix(contentType, "/ecmascript")
}

func invertable(v string) bool {
	switch v {
	case "true", "false", "1", "0":
		return true
	}
	return false
}

func invert(v string) string {
	switch v {
	case "true":
		return "false"
	case "false":
		return "true"
	case "1":
		return "0"
	case "0":
		return "1"
	}
	return v
}

func looksJSON(body []byte) bool {
	body = bytes.TrimLeft(body, " \t\r\n")
	return len(body) > 0 && (body[0] == '{' || body[0] == '[')
}

func bodyKeys(contentType string, body []byte) []key {
	if looksBinary(body) {
		return nil
	}
	contentType = mediaType(contentType)
	if keys, ok := jsonBodyKeys(contentType, body); ok {
		return keys
	}
	switch contentType {
	case "text/html":
		keys, _ := htmlHarvest(body)
		return keys
	case "application/x-www-form-urlencoded":
		return queryKeys(string(body))
	}
	return nil
}

func jsonBodyKeys(contentType string, body []byte) ([]key, bool) {
	switch {
	case isJSONType(contentType):
	case contentType == "text/html" || contentType == "application/x-www-form-urlencoded" || !IsTexty(contentType) || !looksJSON(body):
		return nil, false
	}
	return jsonKeys(body), true
}

func requestKeys(request []byte) []key {
	head := flowstore.SplitHead(request)
	req, err := httpx.ParseRequestHead(head)
	if err != nil {
		return nil
	}
	var out []key
	if _, rawQuery, ok := strings.Cut(req.Target, "?"); ok {
		out = append(out, queryKeys(rawQuery)...)
	}
	out = append(out, bodyKeys(mediaType(req.Headers.ContentType()), request[len(head):])...)
	for _, cookie := range cookieNames(strings.Join(req.Headers.GetAll("Cookie"), "; ")) {
		out = append(out, key{name: cookie})
	}
	return dedupeKeys(out)
}

func jsonKeys(body []byte) []key {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var out []key
	var readValue func(prefix string) (string, error)
	readValue = func(prefix string) (string, error) {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		delim, isDelim := tok.(json.Delim)
		if !isDelim {
			return primitiveFlag(tok), nil
		}
		switch delim {
		case '{':
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return "", err
				}
				name, _ := keyTok.(string)
				if prefix != "" {
					name = prefix + "[" + name + "]"
				}
				i := len(out)
				out = append(out, key{name: name})
				flag, err := readValue(name)
				if err != nil {
					return "", err
				}
				out[i].flag = flag
			}
			_, err = dec.Token()
			return "", err
		case '[':
			for dec.More() {
				if _, err := readValue(prefix); err != nil {
					return "", err
				}
			}
			_, err = dec.Token()
			return "", err
		}
		return "", nil
	}
	if _, err := readValue(""); err != nil {
		return nil
	}
	return out
}

func primitiveFlag(tok any) string {
	var s string
	switch v := tok.(type) {
	case bool:
		s = strconv.FormatBool(v)
	case string:
		s = v
	case json.Number:
		s = v.String()
	}
	if invertable(s) {
		return s
	}
	return ""
}

func htmlHarvest(body []byte) ([]key, []string) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, nil
	}
	var keys []key
	var links []string
	var scripts []string
	doc.Find("input[name], textarea[name], select[name], button[name]").Each(func(_ int, s *goquery.Selection) {
		name, ok := s.Attr("name")
		if !ok || name == "" {
			return
		}
		k := key{name: name}
		if goquery.NodeName(s) == "input" {
			if value, ok := s.Attr("value"); ok && invertable(value) {
				k.flag = value
			}
		}
		keys = append(keys, k)
	})
	doc.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
		if href, ok := s.Attr("href"); ok {
			if _, rawQuery, found := strings.Cut(href, "?"); found {
				keys = append(keys, queryKeys(rawQuery)...)
			}
		}
	})
	doc.Find("script").Each(func(_ int, s *goquery.Selection) {
		if _, ok := s.Attr("src"); ok {
			return
		}
		content := s.Text()
		for _, m := range scriptKeyRe.FindAllStringSubmatch(content, -1) {
			keys = append(keys, key{name: m[1]})
		}
		if content != "" {
			scripts = append(scripts, content)
		}
	})
	doc.Find("a[href], script[src], form[action]").Each(func(_ int, s *goquery.Selection) {
		var value string
		var ok bool
		switch goquery.NodeName(s) {
		case "a":
			value, ok = s.Attr("href")
		case "script":
			value, ok = s.Attr("src")
		case "form":
			value, ok = s.Attr("action")
		}
		if ok && isUsableLink(value) {
			links = append(links, value)
		}
	})
	for _, src := range scripts {
		links = append(links, callJSLinks([]byte(src))...)
	}
	return dedupeKeys(keys), dedupe(links)
}

func queryKeys(rawQuery string) []key {
	rawQuery = strings.TrimPrefix(rawQuery, "?")
	if rawQuery == "" {
		return nil
	}
	var out []key
	for _, pair := range strings.Split(rawQuery, "&") {
		name, value, hasValue := strings.Cut(pair, "=")
		if decoded, err := url.QueryUnescape(name); err == nil {
			name = decoded
		}
		if name == "" {
			continue
		}
		k := key{name: name}
		if hasValue {
			if decoded, err := url.QueryUnescape(value); err == nil && invertable(decoded) {
				k.flag = decoded
			}
		}
		out = append(out, k)
	}
	return dedupeKeys(out)
}

func cookieNames(header string) []string {
	if header == "" {
		return nil
	}
	var out []string
	for _, pair := range strings.Split(header, ";") {
		name, _, _ := strings.Cut(strings.TrimSpace(pair), "=")
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

func LinksFromBody(contentType string, body []byte) []string {
	contentType = mediaType(contentType)
	var out []string
	switch {
	case contentType == "text/html":
		_, out = htmlHarvest(body)
	case isJSContentType(contentType):
		out = callJSLinks(body)
	}
	return dedupe(append(out, regexLinks(body)...))
}

func regexLinks(body []byte) []string {
	text := string(body)
	var out []string
	for _, m := range absoluteLinkRe.FindAllString(text, -1) {
		if trimmed := strings.TrimRight(m, ".,;:!?)]'\""); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	for _, m := range pathLinkRe.FindAllStringSubmatch(text, -1) {
		if p := m[2]; p != "" && p != "/" {
			out = append(out, p)
		}
	}
	return out
}

func isUsableLink(value string) bool {
	if value == "" || strings.HasPrefix(value, "#") {
		return false
	}
	lower := strings.ToLower(value)
	for _, scheme := range excludedScheme {
		if strings.HasPrefix(lower, scheme) {
			return false
		}
	}
	return true
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func dedupeKeys(in []key) []key {
	seen := map[string]bool{}
	var out []key
	for _, k := range in {
		if !seen[k.name] {
			seen[k.name] = true
			out = append(out, k)
		}
	}
	return out
}
