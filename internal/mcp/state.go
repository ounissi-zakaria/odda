package mcp

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/ounissi-zakaria/odda/internal/ast"
	"github.com/ounissi-zakaria/odda/internal/browser"
	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/driver"
	"github.com/ounissi-zakaria/odda/internal/fas"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/proxy"
	"github.com/ounissi-zakaria/odda/internal/proxyscript"
	"github.com/ounissi-zakaria/odda/internal/request"
	"github.com/ounissi-zakaria/odda/internal/rules"
	"github.com/ounissi-zakaria/odda/internal/scanner"
	"github.com/ounissi-zakaria/odda/internal/ws"
)

// See ADR-0034, ADR-0036, ADR-0042, ADR-0061.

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
	st.Proxy, err = proxy.New(proxy.Options{Capture: flowstore.NewCapture(st.Writer), Chain: st.Scripts, WS: st.WS, CARoot: filepath.Join(cfgHome, "ca")})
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
	if cfg.StaleBrowserTimeout > 0 {
		st.wg.Add(1)
		go func() {
			defer st.wg.Done()
			st.Browsers.RunStaleReaper(ctx, time.Duration(cfg.StaleBrowserTimeout)*time.Second)
		}()
	}
	return st, nil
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
