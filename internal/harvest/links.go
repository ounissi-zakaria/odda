package harvest

import (
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// Secret is one credential-like finding: kind, value, severity.
type Secret struct {
	Kind     string
	Value    string
	Severity string
}

var (
	absoluteLinkRe = regexp.MustCompile(`https?://[^\s"'<>\\]+`)
	pathLinkRe     = regexp.MustCompile("(^|[\\s\"'`(=,:;?\\[{])((/[A-Za-z0-9_][A-Za-z0-9_\\-./~]*)(\\?[A-Za-z0-9_\\-./~?&=%]*)?)")
	excludedScheme = []string{"data:", "javascript:", "mailto:", "tel:", "blob:", "about:", "chrome:", "file:"}

	secretPatterns = []struct {
		kind     string
		severity string
		re       *regexp.Regexp
	}{
		{"aws-access-key", "high", regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
		{"github-token", "high", regexp.MustCompile(`ghp_[A-Za-z0-9]{36}`)},
		{"google-api-key", "high", regexp.MustCompile(`AIza[0-9A-Za-z\-_]{35}`)},
		{"private-key", "high", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
		{"jwt", "medium", regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{5,}`)},
	}
)

// LinksFromBody extracts Links from a response body, routed by content
// type: HTML gets attribute parsing plus jsluice over inline scripts,
// JS gets jsluice, and every text body gets the regex pass. Deduped,
// first-seen order.
func LinksFromBody(contentType string, body []byte) []string {
	var out []string
	switch {
	case contentType == "text/html":
		out = htmlAttributeLinks(body)
		out = append(out, LinksFromJS(body)...)
	case isJSContentType(contentType):
		out = LinksFromJS(body)
	}
	return dedupe(append(out, regexLinks(body)...))
}

// SecretsFromBody extracts Secrets from a response body: jsluice matchers
// on JS and on inline scripts in HTML, plus the curated regex set on
// every text body.
func SecretsFromBody(contentType string, body []byte) []Secret {
	var out []Secret
	if contentType == "text/html" || isJSContentType(contentType) {
		out = append(out, SecretsFromJS(body)...)
	}
	out = append(out, regexSecrets(body)...)
	return dedupeSecrets(out)
}

// regexLinks finds absolute http(s) URLs and path-shaped strings in any
// text. Absolutes first, then paths.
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

// htmlAttributeLinks pulls href/src/action attribute values in document
// order, skipping excluded schemes and fragments.
func htmlAttributeLinks(body []byte) []string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return nil
	}
	var out []string
	doc.Find("a[href], script[src], form[action]").Each(func(_ int, s *goquery.Selection) {
		node := s.Get(0)
		if node == nil {
			return
		}
		var value string
		switch node.Data {
		case "a":
			value, _ = s.Attr("href")
		case "script":
			value, _ = s.Attr("src")
		case "form":
			value, _ = s.Attr("action")
		}
		if isUsableLink(value) {
			out = append(out, value)
		}
	})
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

func regexSecrets(body []byte) []Secret {
	var out []Secret
	seen := map[string]bool{}
	for _, p := range secretPatterns {
		for _, m := range p.re.FindAllString(string(body), -1) {
			key := p.kind + "\x00" + m
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, Secret{Kind: p.kind, Value: m, Severity: p.severity})
		}
	}
	return out
}

func isJSContentType(contentType string) bool {
	return strings.HasSuffix(contentType, "/javascript") ||
		contentType == "application/x-javascript" ||
		strings.HasSuffix(contentType, "/ecmascript")
}

func dedupeSecrets(in []Secret) []Secret {
	seen := map[string]bool{}
	var out []Secret
	for _, s := range in {
		key := s.Kind + "\x00" + s.Value
		if !seen[key] {
			seen[key] = true
			out = append(out, s)
		}
	}
	return out
}
