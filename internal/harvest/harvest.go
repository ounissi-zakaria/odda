package harvest

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"odda-fas/internal/flowstore"
)

var (
	wordSplitHyphen = regexp.MustCompile(`[^.a-zA-Z0-9_-]+`)
	wordSplitPlain  = regexp.MustCompile(`[^a-zA-Z0-9]+`)
)

func Words(data []byte) []string {
	seen := map[string]bool{}
	var out []string
	add := func(tok string) {
		if len(tok) < 3 || seen[tok] {
			return
		}
		seen[tok] = true
		out = append(out, tok)
	}
	for _, tok := range wordSplitHyphen.Split(string(data), -1) {
		add(tok)
	}
	for _, tok := range wordSplitPlain.Split(string(data), -1) {
		add(tok)
	}
	return out
}

func IsTexty(contentType string) bool {
	if contentType == "" {
		return true
	}
	return strings.HasPrefix(contentType, "text/") ||
		strings.Contains(contentType, "json") ||
		strings.Contains(contentType, "javascript") ||
		strings.Contains(contentType, "ecmascript") ||
		strings.Contains(contentType, "xml") ||
		contentType == "application/x-www-form-urlencoded"
}

func CandidatesFromBody(contentType string, body []byte) []string {
	switch {
	case contentType == "application/json" || strings.HasSuffix(contentType, "+json"):
		return JSONKeys(body)
	case contentType == "text/html":
		return htmlCandidates(body)
	case contentType == "application/x-www-form-urlencoded":
		return queryKeys(string(body))
	}
	return nil
}

func CandidatesFromRequest(request []byte) []string {
	var out []string
	seen := map[string]bool{}
	add := func(names []string) {
		for _, n := range names {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}

	pr := flowstore.ParseRequest(request)
	if _, rawQuery, ok := strings.Cut(pr.Target, "?"); ok {
		add(queryKeys(rawQuery))
	}
	contentType := pr.Header("Content-Type")
	add(CandidatesFromBody(contentType, pr.Body))
	for _, cookie := range parseCookieHeader(pr.Header("Cookie")) {
		add([]string{cookie})
	}
	return out
}

func JSONKeys(body []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(body))
	var out []string
	var readValue func(prefix string) error
	readValue = func(prefix string) error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, isDelim := tok.(json.Delim)
		if !isDelim {
			return nil
		}
		switch delim {
		case '{':
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				name := keyTok.(string)
				if prefix != "" {
					name = prefix + "[" + name + "]"
				}
				out = append(out, name)
				if err := readValue(name); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		case '[':
			for dec.More() {
				if err := readValue(prefix); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		}
		return nil
	}
	if err := readValue(""); err != nil {
		return nil
	}
	return out
}

func htmlCandidates(body []byte) []string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return nil
	}
	var out []string
	doc.Find("input[name], textarea[name], select[name], button[name]").Each(func(_ int, s *goquery.Selection) {
		if name, ok := s.Attr("name"); ok && name != "" {
			out = append(out, name)
		}
	})
	doc.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
		href, ok := s.Attr("href")
		if !ok {
			return
		}
		if _, rawQuery, found := strings.Cut(href, "?"); found {
			out = append(out, queryKeys(rawQuery)...)
		}
	})
	return dedupe(out)
}

func queryKeys(rawQuery string) []string {
	rawQuery = strings.TrimPrefix(rawQuery, "?")
	if rawQuery == "" {
		return nil
	}
	var out []string
	for _, pair := range strings.Split(rawQuery, "&") {
		key, _, found := strings.Cut(pair, "=")
		if !found {
			key = pair
		}
		if decoded, err := url.QueryUnescape(key); err == nil {
			key = decoded
		}
		if key != "" {
			out = append(out, key)
		}
	}
	return dedupe(out)
}

func parseCookieHeader(header string) []string {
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
