package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/ounissi-zakaria/odda/internal/browser"
	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/mcp"
	"github.com/ounissi-zakaria/odda/internal/paths"
	"github.com/ounissi-zakaria/odda/internal/version"
)

const usage = `odda — Browser automation and HTTP traffic capture for AI agents (MCP server + one helper command).

All automation, capture, and analysis lives behind the MCP tools exposed by
'odda mcp' — see the README for harness config.

Usage:
  odda [flags]
  odda [command]

Available Commands:
  mcp                  Run the odda MCP server over stdio (spawned by a harness)
  init-chrome-profile  One-time: open a visible Chrome to configure the base profile

Flags:
  -V, --version   version of odda
`

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch args[0] {
	case "--version", "-V":
		fmt.Println("odda " + version.Version)
	case "mcp":
		os.Exit(runMCP(args[1:]))
	case "init-chrome-profile":
		os.Exit(initChromeProfile())
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "odda: unknown command %q\n\n%s", args[0], usage)
		os.Exit(2)
	}
}

func runMCP(args []string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Run the odda MCP server over stdio. The flags below override the session config files: the global ~/.config/odda/config.toml, then the project .odda/config.toml.")
		fs.PrintDefaults()
	}
	maxBrowsers := fs.Int("max-browsers", -1, "Maximum concurrently open browsers, 0 for unlimited (default 3).")
	stale := fs.Int("stale-browser-timeout", -1, "Auto-close a browser no tool call has targeted for this many seconds, 0 to disable (default 0).")
	vncBind := fs.String("vnc-bind", "", "IP address the per-browser noVNC endpoints bind (default 127.0.0.1). Raw VNC ports stay loopback-only.")
	insecure := fs.Bool("insecure", false, "Skip TLS certificate verification on origin and HTTPS upstream handshakes, and default request_send and fas_guess to insecure (default false).")
	upstream := fs.String("upstream", "", "Upstream HTTP(S) proxy URL for the proxy and fas_guess, e.g. http://[user:pass@]host:port (empty for direct egress).")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	overrides := config.Overrides{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "max-browsers":
			overrides["max_browsers"] = int64(*maxBrowsers)
		case "stale-browser-timeout":
			overrides["stale_browser_timeout"] = int64(*stale)
		case "vnc-bind":
			overrides["vnc_bind"] = *vncBind
		case "insecure":
			overrides["insecure"] = *insecure
		case "upstream":
			overrides["upstream"] = *upstream
		}
	})
	cfg, err := config.Load(overrides, "", "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 2
	}
	st, err := mcp.NewState(cfg, paths.ProjectDataDir(), paths.ConfigHome())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	defer st.Close()
	if err := mcp.Run(context.Background(), st); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}

func initChromeProfile() int {
	result, err := browser.InitChromeProfile(paths.ConfigHome())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	chrome, _ := result["chrome"].(string)
	profileDir, _ := result["profile_dir"].(string)
	status, _ := result["status"].(string)
	fmt.Printf("Chrome: %s\nProfile dir: %s\nStatus: %s\n", chrome, profileDir, status)
	return 0
}
