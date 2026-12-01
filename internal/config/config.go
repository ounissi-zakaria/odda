package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/ounissi-zakaria/odda/internal/paths"
)

// See ADR-0042.

type Config struct {
	MaxBrowsers         int
	StaleBrowserTimeout int
	VNCBind             string
}

func Defaults() Config { return Config{MaxBrowsers: 3, StaleBrowserTimeout: 0, VNCBind: "127.0.0.1"} }

var ErrConfig = errors.New("config error")

type ConfigError struct{ msg string }

func (e *ConfigError) Error() string { return e.msg }

func repr(v any) string {
	switch x := v.(type) {
	case string:
		return "'" + x + "'"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int64:
		return strconv.FormatInt(x, 10)
	case nil:
		return "None"
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return fmt.Sprintf("%v", v)
}

func validate(key string, value any, source string) (any, error) {
	switch key {
	case "max_browsers", "stale_browser_timeout":
		n, ok := value.(int64)
		if !ok || n < 0 {
			return 0, &ConfigError{fmt.Sprintf("%s: %s must be a non-negative integer, got %s", source, repr(key), repr(value))}
		}
		return int(n), nil
	case "vnc_bind":
		s, ok := value.(string)
		if !ok || net.ParseIP(s) == nil {
			return "", &ConfigError{fmt.Sprintf("%s: %s must be an IP address literal (e.g. \"127.0.0.1\"), got %s", source, repr(key), repr(value))}
		}
		return s, nil
	}
	keys := []string{"max_browsers", "stale_browser_timeout", "vnc_bind"}
	sort.Strings(keys)
	return nil, &ConfigError{fmt.Sprintf("%s: unknown config key %s; valid keys: %s", source, repr(key), strings.Join(keys, ", "))}
}

// Overrides are CLI flag values keyed by config key; nil entries are skipped.
type Overrides map[string]any

// Load resolves the three levels: defaults, then the global and project
// files in that order, then overrides.
func Load(overrides Overrides, globalPath, projectPath string) (Config, error) {
	if globalPath == "" {
		globalPath = paths.ConfigHome() + string(os.PathSeparator) + paths.ConfigFileName
	}
	if projectPath == "" {
		projectPath = paths.ProjectDataDir() + string(os.PathSeparator) + paths.ConfigFileName
	}
	cfg := Defaults()
	values := map[string]any{}
	for _, path := range []string{globalPath, projectPath} {
		table, err := readTOML(path)
		if err != nil {
			return cfg, err
		}
		for key, raw := range table {
			v, err := validate(key, raw, path)
			if err != nil {
				return cfg, err
			}
			values[key] = v
		}
	}
	for key, raw := range overrides {
		if raw == nil {
			continue
		}
		switch x := raw.(type) {
		case int:
			raw = int64(x)
		case string:
			if n, err := strconv.Atoi(x); err == nil && (key == "max_browsers" || key == "stale_browser_timeout") {
				raw = int64(n)
			}
		}
		source := "command line flag --" + strings.ReplaceAll(key, "_", "-")
		v, err := validate(key, raw, source)
		if err != nil {
			return cfg, err
		}
		values[key] = v
	}
	if v, ok := values["max_browsers"]; ok {
		cfg.MaxBrowsers = v.(int)
	}
	if v, ok := values["stale_browser_timeout"]; ok {
		cfg.StaleBrowserTimeout = v.(int)
	}
	if v, ok := values["vnc_bind"]; ok {
		cfg.VNCBind = v.(string)
	}
	return cfg, nil
}

func readTOML(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, &ConfigError{fmt.Sprintf("%s: cannot read config (%v)", path, err)}
	}
	var table map[string]any
	if _, err := toml.Decode(string(data), &table); err != nil {
		return nil, &ConfigError{fmt.Sprintf("%s: invalid TOML (%v)", path, err)}
	}
	return table, nil
}
