package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/ounissi-zakaria/odda/internal/paths"
)

// See ADR-0062, ADR-0063, ADR-0066, ADR-0067, ADR-0068.

type Config struct {
	MaxBrowsers         int
	StaleBrowserTimeout int
	VNCBind             string
	Insecure            bool
	Upstream            string
	IgnoreHosts         []string
}

func Defaults() Config {
	return Config{
		MaxBrowsers:         3,
		StaleBrowserTimeout: 0,
		VNCBind:             "127.0.0.1",
		IgnoreHosts:         []string{},
	}
}

func (c Config) Map() map[string]any {
	ignore := make([]string, len(c.IgnoreHosts))
	copy(ignore, c.IgnoreHosts)
	return map[string]any{
		"max_browsers":          c.MaxBrowsers,
		"stale_browser_timeout": c.StaleBrowserTimeout,
		"vnc_bind":              c.VNCBind,
		"insecure":              c.Insecure,
		"upstream":              RedactUpstream(c.Upstream),
		"ignore_hosts":          ignore,
	}
}

func Diff(prev, next Config) []string {
	changed := []string{}
	if !slices.Equal(prev.IgnoreHosts, next.IgnoreHosts) {
		changed = append(changed, "ignore_hosts")
	}
	if prev.Insecure != next.Insecure {
		changed = append(changed, "insecure")
	}
	if prev.MaxBrowsers != next.MaxBrowsers {
		changed = append(changed, "max_browsers")
	}
	if prev.StaleBrowserTimeout != next.StaleBrowserTimeout {
		changed = append(changed, "stale_browser_timeout")
	}
	if prev.Upstream != next.Upstream {
		changed = append(changed, "upstream")
	}
	if prev.VNCBind != next.VNCBind {
		changed = append(changed, "vnc_bind")
	}
	return changed
}

func NormalizeIgnoreHost(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("ignore_hosts entry must not be empty (use an exact host like 'example.com' or wildcard '*.example.com')")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", fmt.Errorf("ignore_hosts entry %s must not contain whitespace", repr(raw))
	}
	if strings.Contains(raw, "://") {
		return "", fmt.Errorf("ignore_hosts entry %s must be a host pattern, not a URL (omit scheme)", repr(raw))
	}
	if strings.ContainsAny(raw, "/?#") {
		return "", fmt.Errorf("ignore_hosts entry %s must not contain a path, query, or fragment", repr(raw))
	}
	s := strings.ToLower(raw)
	if strings.HasPrefix(s, "*.") {
		rest := s[2:]
		if rest == "" || strings.Contains(rest, "*") {
			return "", fmt.Errorf("invalid wildcard ignore_hosts entry %s: use '*.domain'", repr(raw))
		}
		if _, err := netip.ParseAddr(rest); err == nil {
			return "", fmt.Errorf("wildcard ignore_hosts entry %s cannot target an IP address", repr(raw))
		}
		if err := validateHostPattern(rest, raw); err != nil {
			return "", err
		}
		return "*." + rest, nil
	}
	if strings.Contains(s, "*") {
		return "", fmt.Errorf("invalid wildcard ignore_hosts entry %s: only a leading '*.' wildcard is supported", repr(raw))
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		if addr.Zone() != "" {
			return "", fmt.Errorf("ignore_hosts IP address %s must not include a zone identifier (use %s)", repr(raw), repr(addr.WithZone("").String()))
		}
		return addr.String(), nil
	}
	if err := validateHostPattern(s, raw); err != nil {
		return "", err
	}
	return s, nil
}

func NormalizeIgnoreHosts(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		norm, err := NormalizeIgnoreHost(item)
		if err != nil {
			return nil, err
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out, nil
}

func validateHostPattern(host, raw string) error {
	if strings.ContainsAny(host, ":[]") {
		return fmt.Errorf("ignore_hosts entry %s must not include a port or brackets (use a bare host or IP literal)", repr(raw))
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return fmt.Errorf("ignore_hosts entry %s must not start or end with '.' (use 'example.com' or '*.example.com')", repr(raw))
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return fmt.Errorf("ignore_hosts entry %s contains an empty label ('..')", repr(raw))
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("ignore_hosts entry %s has label %s starting or ending with '-'", repr(raw), repr(label))
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
				return fmt.Errorf("ignore_hosts entry %s contains invalid character %q (use letters, digits, '-', '_', and '.')", repr(raw), c)
			}
		}
	}
	return nil
}

func MatchIgnoreHost(patterns []string, host string) bool {
	if len(patterns) == 0 || host == "" {
		return false
	}
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if h == "" {
		return false
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		h = addr.String()
	}
	for _, p := range patterns {
		if strings.HasPrefix(p, "*.") {
			suffix := p[1:]
			if len(h) > len(suffix) && strings.HasSuffix(h, suffix) {
				return true
			}
			continue
		}
		if h == p {
			return true
		}
	}
	return false
}

func IsSOCKS5Scheme(scheme string) bool {
	s := strings.ToLower(scheme)
	return s == "socks5" || s == "socks5h"
}

func ParseUpstream(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "://") {
		return nil, fmt.Errorf("upstream URL %s must include a scheme: supported schemes are http://, https://, socks5://, and socks5h://", repr(raw))
	}
	scheme := strings.ToLower(strings.SplitN(raw, "://", 2)[0])
	if scheme != "http" && scheme != "https" && !IsSOCKS5Scheme(scheme) {
		return nil, fmt.Errorf("unsupported upstream proxy scheme %s: supported schemes are http://, https://, socks5://, and socks5h://", repr(scheme))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid upstream proxy URL %s", repr(RedactUpstream(raw)))
	}
	if IsSOCKS5Scheme(scheme) {
		portStr := u.Port()
		if portStr == "" {
			return nil, fmt.Errorf("SOCKS5 upstream URL %s must include an explicit port (e.g. socks5://127.0.0.1:1080)", repr(u.Redacted()))
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid upstream proxy port %s in %s (must be 1-65535)", repr(portStr), repr(u.Redacted()))
		}
		if u.User != nil {
			user := u.User.Username()
			pass, _ := u.User.Password()
			if len(user) == 0 {
				return nil, fmt.Errorf("SOCKS5 upstream credentials in %s must include a non-empty username", repr(u.Redacted()))
			}
			if len(user) > 255 || len(pass) > 255 {
				return nil, fmt.Errorf("SOCKS5 upstream username and password must each be at most 255 bytes")
			}
		}
	}
	return u, nil
}

func RedactUpstream(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err == nil {
		if u.User == nil {
			return raw
		}
		return u.Redacted()
	}
	schemeEnd := strings.Index(raw, "://")
	if schemeEnd < 0 {
		return raw
	}
	rest := raw[schemeEnd+3:]
	authEnd := strings.IndexAny(rest, "/?#")
	authority := rest
	suffix := ""
	if authEnd >= 0 {
		authority = rest[:authEnd]
		suffix = rest[authEnd:]
	}
	at := strings.LastIndexByte(authority, '@')
	if at < 0 {
		return raw
	}
	userinfo := authority[:at]
	host := authority[at+1:]
	if colon := strings.IndexByte(userinfo, ':'); colon >= 0 {
		userinfo = userinfo[:colon] + ":xxxxx"
	}
	return raw[:schemeEnd+3] + userinfo + "@" + host + suffix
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
	case "ignore_hosts", "append_ignore_hosts":
		return validateIgnoreHosts(key, value, prefix)
	}
	keys := []string{"append_ignore_hosts", "ignore_hosts", "insecure", "max_browsers", "stale_browser_timeout", "upstream", "vnc_bind"}
	sort.Strings(keys)
	return nil, &ConfigError{fmt.Sprintf("%sunknown config key %s; valid keys: %s", prefix, repr(key), strings.Join(keys, ", "))}
}

func validateIgnoreHosts(key string, value any, prefix string) ([]string, error) {
	var raw []string
	switch v := value.(type) {
	case []string:
		raw = v
	case []any:
		raw = make([]string, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, &ConfigError{fmt.Sprintf("%s%s entries must be strings, got %s", prefix, repr(key), repr(item))}
			}
			raw[i] = s
		}
	default:
		return nil, &ConfigError{fmt.Sprintf("%s%s must be a list of strings, got %s", prefix, repr(key), repr(value))}
	}
	out, err := NormalizeIgnoreHosts(raw)
	if err != nil {
		return nil, &ConfigError{fmt.Sprintf("%s%s: %s", prefix, repr(key), err.Error())}
	}
	return out, nil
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
	case "ignore_hosts":
		cfg.IgnoreHosts = v.([]string)
	case "append_ignore_hosts":
		cfg.IgnoreHosts = appendUnique(cfg.IgnoreHosts, v.([]string))
	}
	return nil
}

func appendUnique(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	seen := make(map[string]bool, len(base)+len(extra))
	for _, s := range base {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range extra {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func Apply(base Config, overrides Overrides, source string) (Config, error) {
	next := base
	next.IgnoreHosts = append([]string{}, base.IgnoreHosts...)
	keys := make([]string, 0, len(overrides))
	hasAppend := false
	for key := range overrides {
		if key == "append_ignore_hosts" {
			hasAppend = true
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if hasAppend {
		keys = append(keys, "append_ignore_hosts")
	}
	for _, key := range keys {
		raw := overrides[key]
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

func Load(globalPath, projectPath string) (Config, error) {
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
