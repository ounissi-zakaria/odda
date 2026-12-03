package paths

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	ConfigHomeEnv    = "ODDA_CONFIG_HOME"
	BaseProfileName  = "chrome-profile"
	RulesDirName     = "rules"
	DataDirName      = ".odda"
	ConfigFileName   = "config.toml"
	DefaultConfigDir = ".config/odda"
)

func ConfigHome() string {
	if override := os.Getenv(ConfigHomeEnv); override != "" {
		return expandUser(override)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, filepath.FromSlash(DefaultConfigDir))
}

func expandUser(p string) string {
	if p == "~" || filepath.IsAbs(p) {
		return p
	}
	if rest, ok := trimPrefix(p, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, filepath.FromSlash(rest))
	}
	return p
}

func trimPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):], true
	}
	return s, false
}

func BaseProfileDir() string { return filepath.Join(ConfigHome(), BaseProfileName) }

func GlobalRulesDir() string { return filepath.Join(ConfigHome(), RulesDirName) }

func ProjectDataDir() string {
	abs, _ := filepath.Abs(DataDirName)
	return abs
}

func IsSingleSegment(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00")
}
