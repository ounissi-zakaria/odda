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
		fmt.Fprintln(os.Stderr, "Run the odda MCP server over stdio. Session settings are read from ~/.config/odda/config.toml and .odda/config.toml (and may be overridden live via config_set).")
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "odda mcp: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	cfg, err := config.Load("", "")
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
