// Package words serves fas's bundled Wordlists — param-miner's curated
// lists (Apache-2.0, see data/PARAM-MINER-LICENSE) — plus loading of
// operator-referenced Wordlist files by path.
package words

import (
	"embed"
	"fmt"
	"os"
	"strings"
)

//go:embed data/params data/headers data/boring_headers data/wafparams
var files embed.FS

// Params is the core bundled Candidate names for url, body and
// cookie guessing.
func Params() []string {
	return lines("data/params")
}

// WafParams is the bundled WAF-detection names, always included in a
// pool regardless of where.
func WafParams() []string {
	return lines("data/wafparams")
}

// Headers is the Candidate pool for header guessing: the headers list
// with the boring, well-known headers removed.
func Headers() []string {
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

// LoadFile reads an operator Wordlist file: one name per line.
func LoadFile(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("wordlist %s: %w", path, err)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			out = append(out, name)
		}
	}
	return out, nil
}

func lines(name string) []string {
	data, err := files.ReadFile(name)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			out = append(out, name)
		}
	}
	return out
}
