package paths

import (
	"os"
	"path/filepath"
)

const (
	ConfigHomeEnv    = "ODDA_CONFIG_HOME"
	BaseProfileName  = "chrome-profile"
	RulesDirName     = "rules"
	DataDirName      = ".odda"
	ConfigFileName   = "config.toml"
	DefaultConfigDir = ".config/odda"
)

// ConfigHome is the machine-global state root: $ODDA_CONFIG_HOME when set,
// else ~/.config/odda.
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

// BaseProfileDir is the seed Chrome profile under the config home.
func BaseProfileDir() string { return filepath.Join(ConfigHome(), BaseProfileName) }

// GlobalRulesDir is the global Rule slots' home.
func GlobalRulesDir() string { return filepath.Join(ConfigHome(), RulesDirName) }

// ProjectDataDir is the Data dir under the working directory.
func ProjectDataDir() string {
	abs, _ := filepath.Abs(DataDirName)
	return abs
}
