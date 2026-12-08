package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/ounissi-zakaria/odda/internal/paths"
)

// See ADR-0062, ADR-0063.

type Config struct {
	MaxBrowsers         int
	StaleBrowserTimeout int
	VNCBind             string
	Insecure            bool
	Upstream            string
}

func Defaults() Config { return Config{MaxBrowsers: 3, StaleBrowserTimeout: 0, VNCBind: "127.0.0.1"} }

func (c Config) Map() map[string]any {
	return map[string]any{
		"max_browsers":          c.MaxBrowsers,
		"stale_browser_timeout": c.StaleBrowserTimeout,
		"vnc_bind":              c.VNCBind,
		"insecure":              c.Insecure,
		"upstream":              RedactUpstream(c.Upstream),
	}
}

func ParseUpstream(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "://") {
		return nil, fmt.Errorf("upstream URL %s must include a scheme: only http:// and https:// upstreams are supported (no SOCKS)", repr(raw))
	}
	scheme := strings.ToLower(strings.SplitN(raw, "://", 2)[0])
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("unsupported upstream proxy scheme %s: only http:// and https:// upstreams are supported (no SOCKS)", repr(scheme))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid upstream proxy URL %s", repr(raw))
	}
	return u, nil
}

func RedactUpstream(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Redacted()
}

func UpstreamBasicAuth(u *url.URL) string {
	if u == nil || u.User == nil {
		return ""
	}
	pass, _ := u.User.Password()
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+pass))
}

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
	prefix := ""
	if source != "" {
		prefix = source + ": "
	}
	switch key {
	case "max_browsers", "stale_browser_timeout":
		n, ok := value.(int64)
		if !ok || n < 0 {
			return 0, &ConfigError{fmt.Sprintf("%s%s must be a non-negative integer, got %s", prefix, repr(key), repr(value))}
		}
		return int(n), nil
	case "vnc_bind":
		s, ok := value.(string)
		if !ok || net.ParseIP(s) == nil {
			return "", &ConfigError{fmt.Sprintf("%s%s must be an IP address literal (e.g. \"127.0.0.1\"), got %s", prefix, repr(key), repr(value))}
		}
		return s, nil
	case "insecure":
		b, ok := value.(bool)
		if !ok {
			return false, &ConfigError{fmt.Sprintf("%s%s must be a boolean, got %s", prefix, repr(key), repr(value))}
		}
		return b, nil
	case "upstream":
		s, ok := value.(string)
		if !ok {
			return "", &ConfigError{fmt.Sprintf("%s%s must be a string, got %s", prefix, repr(key), repr(value))}
		}
		if _, err := ParseUpstream(s); err != nil {
			return "", &ConfigError{fmt.Sprintf("%s%s: %s", prefix, repr(key), err.Error())}
		}
		return s, nil
	}
	keys := []string{"insecure", "max_browsers", "stale_browser_timeout", "upstream", "vnc_bind"}
	sort.Strings(keys)
	return nil, &ConfigError{fmt.Sprintf("%sunknown config key %s; valid keys: %s", prefix, repr(key), strings.Join(keys, ", "))}
}

func applyKey(cfg *Config, key string, raw any, source string) error {
	v, err := validate(key, raw, source)
	if err != nil {
		return err
	}
	switch key {
	case "max_browsers":
		cfg.MaxBrowsers = v.(int)
	case "stale_browser_timeout":
		cfg.StaleBrowserTimeout = v.(int)
	case "vnc_bind":
		cfg.VNCBind = v.(string)
	case "insecure":
		cfg.Insecure = v.(bool)
	case "upstream":
		cfg.Upstream = v.(string)
	}
	return nil
}

func Apply(base Config, overrides Overrides, source string) (Config, error) {
	next := base
	for key, raw := range overrides {
		if raw == nil {
			continue
		}
		if n, ok := raw.(int); ok {
			raw = int64(n)
		}
		if err := applyKey(&next, key, raw, source); err != nil {
			return base, err
		}
	}
	return next, nil
}

type Overrides map[string]any

func Load(overrides Overrides, globalPath, projectPath string) (Config, error) {
	if globalPath == "" {
		globalPath = paths.ConfigHome() + string(os.PathSeparator) + paths.ConfigFileName
	}
	if projectPath == "" {
		projectPath = paths.ProjectDataDir() + string(os.PathSeparator) + paths.ConfigFileName
	}
	cfg := Defaults()
	for _, path := range []string{globalPath, projectPath} {
		table, err := readTOML(path)
		if err != nil {
			return cfg, err
		}
		if cfg, err = Apply(cfg, Overrides(table), path); err != nil {
			return cfg, err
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
		if err := applyKey(&cfg, key, raw, source); err != nil {
			return cfg, err
		}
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
