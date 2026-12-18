package mcp

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ounissi-zakaria/odda/internal/ast"
	"github.com/ounissi-zakaria/odda/internal/browser"
	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/driver"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/fas"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/paths"
	"github.com/ounissi-zakaria/odda/internal/proxy"
	"github.com/ounissi-zakaria/odda/internal/proxyscript"
	"github.com/ounissi-zakaria/odda/internal/request"
	"github.com/ounissi-zakaria/odda/internal/rules"
	"github.com/ounissi-zakaria/odda/internal/scanner"
	"github.com/ounissi-zakaria/odda/internal/ws"
)

// See ADR-0034, ADR-0036, ADR-0061, ADR-0062, ADR-0063, ADR-0066, ADR-0068.

type State struct {
	Config   config.Config
	DataDir  string
	CfgHome  string
	Writer   *flowstore.Writer
	WS       *ws.Registry
	Proxy    *proxy.Proxy
	Scripts  *proxyscript.Manager
	Driver   *driver.Client
	Browsers *browser.Manager
	Scanner  *scanner.Scanner
	Rules    *rules.Manager
	FAS      *fas.FAS

	cfgMu  sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func NewState(cfg config.Config, dataDir, cfgHome string) (*State, error) {
	ctx, cancel := context.WithCancel(context.Background())
	st := &State{Config: cfg, DataDir: dataDir, CfgHome: cfgHome, ctx: ctx, cancel: cancel}
	st.Writer = flowstore.NewWriter(dataDir)
	st.Writer.Init()
	st.WS = ws.New(st.Writer)
	st.Scripts = proxyscript.NewManager()
	var err error
	st.Proxy, err = proxy.New(proxy.Options{
		Capture:     flowstore.NewCapture(st.Writer),
		Chain:       st.Scripts,
		WS:          st.WS,
		CARoot:      filepath.Join(cfgHome, "ca"),
		Insecure:    cfg.Insecure,
		Upstream:    cfg.Upstream,
		IgnoreHosts: cfg.IgnoreHosts,
	})
	if err != nil {
		cancel()
		return nil, err
	}
	st.Driver, err = driver.Start(ctx)
	if err != nil {
		st.Proxy.Close()
		cancel()
		return nil, err
	}
	st.Browsers = browser.NewManager(cfgHome, cfg, st.Driver, st.Proxy, dataDir)
	st.Scripts.RestoreOnBoot(dataDir)
	st.Scanner = scanner.New(dataDir)
	st.Rules = rules.NewManager(cfgHome, dataDir, st.Scanner)
	if err := st.Rules.RestoreOnBoot(); err != nil {
		slog.Warn("rules restore", "err", err)
	}
	st.FAS, err = fas.New(dataDir, func(o request.ReplayOptions) *request.ReplayClient { return request.NewReplayClient(o) })
	if err != nil {
		st.Close()
		return nil, err
	}
	fas.SetJSLinks(ast.JSLinks)
	st.Writer.SetObserver(func(rec flowstore.Record, cap *flowstore.Captured) {
		st.Scanner.ObserveCaptured(rec, cap)
		st.FAS.ObserveCaptured(rec, cap)
	})
	st.wg.Add(1)
	go func() {
		defer st.wg.Done()
		st.Scanner.Run(ctx)
	}()
	st.wg.Add(1)
	go func() {
		defer st.wg.Done()
		st.Browsers.RunStaleReaper(ctx)
	}()
	return st, nil
}

func (s *State) GlobalConfigPath() string {
	return filepath.Join(s.CfgHome, paths.ConfigFileName)
}

func (s *State) ProjectConfigPath() string {
	return filepath.Join(s.DataDir, paths.ConfigFileName)
}

func (s *State) GetConfig() config.Config {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.Config
}

func (s *State) ReloadConfig() (map[string]any, error) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	next, err := config.Load(s.GlobalConfigPath(), s.ProjectConfigPath())
	if err != nil {
		return nil, errs.Param("%s", err.Error())
	}
	prev := s.Config
	closed, retired, err := s.Proxy.ApplyNetworkConfig(next.Insecure, next.Upstream)
	if err != nil {
		return nil, err
	}
	ignoreChanged, err := s.Proxy.SetIgnoreHosts(next.IgnoreHosts)
	if err != nil {
		return nil, err
	}
	s.Config = next
	s.Browsers.UpdateConfig(next)
	res := next.Map()
	res["changed"] = config.Diff(prev, next)
	var notes []string
	if retired {
		res["closed_connections"] = closed
		notes = append(notes, "affected pooled origin connections were retired so the new proxy configuration applies to subsequent requests immediately; in-flight requests and active tunnels are left running")
	}
	if ignoreChanged {
		notes = append(notes, "ignore_hosts applies to new connections and subsequent plain-HTTP requests; already-open tunnels and in-flight requests are left running")
	}
	if next.VNCBind != prev.VNCBind && s.Browsers.OpenCount() > 0 {
		notes = append(notes, "vnc_bind applies to newly opened browsers; already-open virtual displays keep their existing endpoints")
	}
	if len(notes) > 0 {
		res["note"] = strings.Join(notes, "; ")
	}
	return res, nil
}

func (s *State) Close() {
	s.cancel()
	s.wg.Wait()
	s.Writer.SetObserver(nil)
	s.Browsers.CloseAll()
	s.Proxy.Close()
	s.WS.Close()
	s.FAS.Close()
	s.Driver.Close()
}
