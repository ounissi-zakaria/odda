package harvest

import (
	jsluice "github.com/BishopFox/jsluice"
)

// LinksFromJS runs jsluice's URL matchers over JavaScript source (or an
// HTML document, whose inline scripts jsluice parses itself). This is
// the deep engine: it sees URLs assembled from string concatenation
// that the regex pass cannot.
func LinksFromJS(js []byte) []string {
	analyzer := jsluice.NewAnalyzer(js)
	var out []string
	for _, u := range analyzer.GetURLs() {
		if u.URL != "" {
			out = append(out, u.URL)
		}
	}
	return dedupe(out)
}

// SecretsFromJS runs jsluice's secret matchers over JavaScript source
// (or an HTML document's inline scripts).
func SecretsFromJS(js []byte) []Secret {
	analyzer := jsluice.NewAnalyzer(js)
	var out []Secret
	for _, s := range analyzer.GetSecrets() {
		value := secretDataValue(s.Data)
		if value == "" {
			continue
		}
		out = append(out, Secret{Kind: s.Kind, Value: value, Severity: string(s.Severity)})
	}
	return out
}

// secretDataValue extracts the credential string from a jsluice Secret's
// Data field, whose shape varies by matcher: bare strings, or maps
// keyed by "key"/"value".
func secretDataValue(data any) string {
	switch d := data.(type) {
	case string:
		return d
	case map[string]string:
		if k := d["key"]; k != "" {
			return k
		}
		return d["value"]
	case map[string]any:
		for _, field := range []string{"key", "value"} {
			if s, ok := d[field].(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}
