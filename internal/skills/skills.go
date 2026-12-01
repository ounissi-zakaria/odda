package skills

import (
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

//go:embed userscript proxy-script rule
var files embed.FS

const ExtensionID = "io.modelcontextprotocol/skills"

type File struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

type Skill struct {
	URI         string         `json:"uri"`
	Frontmatter map[string]any `json:"frontmatter"`
	Resources   []File         `json:"resources"`
}

// All lists every embedded skill with its manifest.
func All() ([]Skill, error) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, err
	}
	var out []Skill
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sk, err := load(e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, sk)
	}
	return out, nil
}

func load(name string) (Skill, error) {
	skillMD, err := fs.ReadFile(files, path.Join(name, "SKILL.md"))
	if err != nil {
		return Skill{}, fmt.Errorf("skill %s: %w", name, err)
	}
	fm := ParseFrontmatter(skillMD)
	if fm["name"] != name {
		return Skill{}, fmt.Errorf("skill %s: frontmatter name %v does not match directory", name, fm["name"])
	}
	sk := Skill{URI: "skill://" + name + "/SKILL.md", Frontmatter: fm}
	err = fs.WalkDir(files, name, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := files.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		sk.Resources = append(sk.Resources, File{URI: "skill://" + p, Digest: "sha256:" + fmt.Sprintf("%x", sum), Size: len(data)})
		return nil
	})
	return sk, err
}

// ParseFrontmatter reads the `key: value` lines of a SKILL.md frontmatter
// block; values are strings (JSON-quoted or bare).
func ParseFrontmatter(md []byte) map[string]any {
	out := map[string]any{}
	text := string(md)
	if !strings.HasPrefix(text, "---") {
		return out
	}
	rest := strings.TrimPrefix(text, "---")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return out
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, raw, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		raw = strings.TrimSpace(raw)
		var decoded any
		if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
			if s, isStr := decoded.(string); isStr {
				raw = s
			}
		}
		out[strings.TrimSpace(k)] = raw
	}
	return out
}

// Get returns the skill whose SKILL.md has the given URI.
func Get(uri string) (Skill, bool) {
	all, err := All()
	if err != nil {
		return Skill{}, false
	}
	for _, sk := range all {
		if sk.URI == uri {
			return sk, true
		}
	}
	return Skill{}, false
}

// Read returns a skill file's bytes and MIME type.
func Read(uri string) ([]byte, string, bool) {
	p, ok := strings.CutPrefix(uri, "skill://")
	if !ok {
		return nil, "", false
	}
	data, err := files.ReadFile(p)
	if err != nil {
		return nil, "", false
	}
	return data, MIMEType(p), true
}

func MIMEType(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".md":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".js":
		return "text/javascript"
	case ".txt":
		return "text/plain"
	}
	return "application/octet-stream"
}
