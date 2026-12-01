package fas

import (
	"embed"
	"fmt"
	"os"
	"strings"
)

// See data/PARAM-MINER-LICENSE.
//
//go:embed data/params data/headers data/boring_headers data/wafparams
var files embed.FS

func params() []string { return lines("data/params") }

func wafParams() []string { return lines("data/wafparams") }

func headers() []string {
	boring := map[string]bool{}
	for _, h := range lines("data/boring_headers") {
		boring[strings.ToLower(h)] = true
	}
	var out []string
	for _, h := range lines("data/headers") {
		if !boring[strings.ToLower(h)] {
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
