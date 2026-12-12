package fas

import (
	"embed"
	"fmt"
	"os"
	"strings"
)

//go:embed data/params data/headers data/boring_headers data/wafparams
var files embed.FS

func params() []string { return lines("data/params") }

func wafParams() []string { return lines("data/wafparams") }

var framingHeaders = map[string]bool{
	"connection":        true,
	"content-length":    true,
	"expect":            true,
	"host":              true,
	"keep-alive":        true,
	"proxy-connection":  true,
	"te":                true,
	"trailer":           true,
	"transfer-encoding": true,
	"upgrade":           true,
}

func boringHeaders() map[string]bool {
	out := map[string]bool{}
	for _, h := range lines("data/boring_headers") {
		out[strings.ToLower(h)] = true
	}
	return out
}

func headers() []string {
	boring := boringHeaders()
	var out []string
	for _, h := range lines("data/headers") {
		lower := strings.ToLower(h)
		if !boring[lower] && !framingHeaders[lower] {
			out = append(out, h)
		}
	}
	return out
}

func basicList(where Where) []string {
	if where == WhereHeaders {
		return headers()
	}
	return params()
}

func loadWordlist(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("wordlist %s: %w", path, err)
	}
	return wordlistLines(string(data)), nil
}

func wordlistLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func lines(name string) []string {
	data, err := files.ReadFile(name)
	if err != nil {
		return nil
	}
	return wordlistLines(string(data))
}
