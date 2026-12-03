// See ADR-0034, ADR-0036, ADR-0049.
package rules

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/scanner"
)

const loadTimeout = 5 * time.Second

var scanTimeout = 5 * time.Second

var errTimeout = errors.New("timed out")

type jsRule struct {
	scan    goja.Callable
	hasScan bool
}

type env struct {
	slot     *Slot
	rt       *goja.Runtime
	pats     map[*goja.Object]*scanner.Pattern
	srcPats  map[string]*scanner.Pattern
	ruleObjs []*goja.Object
	scanners []jsRule
	loading  bool
}

type Slot struct {
	name     string
	filename string
	dir      string
	prog     *goja.Program
	mu       sync.Mutex
	cond     *sync.Cond
	idle     []*env
	live     int
	closed   bool
	datasets []string
}

func (s *Slot) Dir() string { return s.dir }

func maxEnvs() int {
	return max(1, min(runtime.NumCPU(), 4))
}

func LoadSlot(name, source, filename string) ([]*scanner.Rule, *Slot, error) {
	return LoadSlotFrom(name, source, filename, "")
}

func LoadSlotFrom(name, source, filename, assetDir string) ([]*scanner.Rule, *Slot, error) {
	if err := checkSlotName(name); err != nil {
		return nil, nil, err
	}
	prog, err := goja.Compile(filename, source, false)
	if err != nil {
		return nil, nil, loadFailure(name, unwrap(err))
	}
	if assetDir == "" {
		assetDir = filepath.Dir(filename)
	}
	s := &Slot{name: name, filename: filename, dir: assetDir, prog: prog}
	s.cond = sync.NewCond(&s.mu)
	e, rules, err := s.load()
	if err != nil {
		return nil, nil, loadFailure(name, err)
	}
	for i, r := range rules {
		if !e.scanners[i].hasScan {
			continue
		}
		index := i
		r.Scan = func(view *scanner.FlowView, bodySpans [][]scanner.Span) ([]scanner.Finding, error) {
			return s.scan(index, r, view, bodySpans)
		}
	}
	s.live = 1
	s.idle = append(s.idle, e)
	return rules, s, nil
}

func (s *Slot) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.live -= len(s.idle)
	s.idle = nil
	s.cond.Broadcast()
}

func (s *Slot) acquire() *env {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if n := len(s.idle); n > 0 {
			e := s.idle[n-1]
			s.idle = s.idle[:n-1]
			return e
		}
		if s.live < maxEnvs() {
			s.live++
			return nil
		}
		s.cond.Wait()
	}
}

func (s *Slot) release(e *env) {
	s.mu.Lock()
	if s.closed {
		s.live--
	} else {
		s.idle = append(s.idle, e)
	}
	s.mu.Unlock()
	s.cond.Broadcast()
}

func (s *Slot) discard() {
	s.mu.Lock()
	s.live--
	s.mu.Unlock()
	s.cond.Broadcast()
}

func (s *Slot) scan(index int, rule *scanner.Rule, view *scanner.FlowView, bodySpans [][]scanner.Span) ([]scanner.Finding, error) {
	e := s.acquire()
	if e == nil {
		var err error
		e, _, err = s.load()
		if err != nil {
			s.discard()
			return nil, err
		}
	}
	findings, err := e.runScan(index, rule, view, bodySpans)
	if err != nil && errors.Is(err, errTimeout) {
		s.discard()
		return nil, err
	}
	s.release(e)
	return findings, err
}

type jsError struct{ name, msg string }

func (e *jsError) Error() string { return e.name + ": " + e.msg }

func loadFailure(name string, err error) error {
	var js *jsError
	switch {
	case errors.As(err, &js):
		return errs.Param("Failed to load rule slot '%s': %s: %s", name, js.name, js.msg)
	case errors.Is(err, errTimeout):
		return errs.Param("Failed to load rule slot '%s': Error: timed out", name)
	}
	return errs.Param("%s", err)
}

func excName(exc *goja.Exception) string {
	if o, ok := exc.Value().(*goja.Object); ok {
		if n := o.Get("name"); n != nil && !goja.IsUndefined(n) {
			return n.String()
		}
	}
	return "Error"
}

func excMessage(exc *goja.Exception) string {
	if o, ok := exc.Value().(*goja.Object); ok {
		if m := o.Get("message"); m != nil && !goja.IsUndefined(m) {
			return m.String()
		}
	}
	if v := exc.Value(); v != nil {
		return strings.TrimSpace(v.String())
	}
	return ""
}

func unwrap(err error) error {
	var (
		exc *goja.Exception
		syn *goja.CompilerSyntaxError
	)
	switch {
	case errors.As(err, &exc):
		return &jsError{excName(exc), excMessage(exc)}
	case errors.As(err, &syn):
		return &jsError{"SyntaxError", strings.TrimPrefix(syn.Error(), "SyntaxError: ")}
	case errors.Is(err, errTimeout):
		return errTimeout
	}
	return err
}

func (e *env) guarded(d time.Duration, fn func() error) error {
	timer := time.AfterFunc(d, func() { e.rt.Interrupt(errTimeout) })
	err := fn()
	fired := !timer.Stop()
	e.rt.ClearInterrupt()
	if err == nil && fired {
		return errTimeout
	}
	return err
}

func (s *Slot) load() (*env, []*scanner.Rule, error) {
	rt := goja.New()
	e := &env{slot: s, rt: rt, pats: map[*goja.Object]*scanner.Pattern{}, srcPats: map[string]*scanner.Pattern{}}
	e.installHost()
	var rules []*scanner.Rule
	e.loading = true
	err := e.guarded(loadTimeout, func() error {
		if _, err := rt.RunProgram(s.prog); err != nil {
			return unwrap(err)
		}
		rulesVal := rt.Get("RULES")
		if rulesVal == nil || goja.IsUndefined(rulesVal) || goja.IsNull(rulesVal) {
			return fmt.Errorf("Rule slot '%s' defines no module-level RULES list", s.name)
		}
		obj, ok := rulesVal.(*goja.Object)
		if !ok || obj.ClassName() != "Array" {
			return fmt.Errorf("Rule slot '%s' RULES must be a list of Rule objects", s.name)
		}
		length := arrayLen(obj)
		if length == 0 {
			return fmt.Errorf("Rule slot '%s' defines an empty RULES list", s.name)
		}
		e.ruleObjs = make([]*goja.Object, length)
		e.scanners = make([]jsRule, length)
		for i := range length {
			o, ok := obj.Get(strconv.Itoa(i)).(*goja.Object)
			if !ok || o.ClassName() != "Object" {
				continue
			}
			e.ruleObjs[i] = o
			if fn, ok := goja.AssertFunction(o.Get("scan")); ok {
				e.scanners[i] = jsRule{scan: fn, hasScan: true}
			}
		}
		var buildErr error
		rules, buildErr = buildRules(e)
		return buildErr
	})
	e.loading = false
	if err != nil {
		return nil, nil, err
	}
	return e, rules, nil
}

func (e *env) runScan(index int, rule *scanner.Rule, view *scanner.FlowView, bodySpans [][]scanner.Span) (findings []scanner.Finding, err error) {
	sc := e.scanners[index]
	jsView := e.buildView(view)
	spansVal := goja.Null()
	if bodySpans != nil {
		spansVal = e.buildSpans(bodySpans)
	}
	defer func() {
		if r := recover(); r != nil {
			err = recovered(r)
		}
	}()
	err = e.guarded(scanTimeout, func() error {
		result, callErr := sc.scan(e.ruleObjs[index], jsView, spansVal)
		if callErr != nil {
			return unwrap(callErr)
		}
		if result == nil || goja.IsNull(result) || goja.IsUndefined(result) {
			return nil
		}
		findings, err = e.findings(result, rule, view.RawRecord().ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return findings, nil
}

func recovered(r any) error {
	switch r := r.(type) {
	case *goja.Exception:
		return &jsError{excName(r), excMessage(r)}
	case error:
		return unwrap(r)
	}
	return &jsError{"Error", fmt.Sprint(r)}
}
