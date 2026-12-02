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

	"github.com/ounissi-zakaria/odda/internal/scanner"
)

const (
	loadTimeout = 5 * time.Second
	scanTimeout = 5 * time.Second
)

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
}

type Slot struct {
	name     string
	filename string
	prog     *goja.Program
	mu       sync.Mutex
	cond     *sync.Cond
	idle     []*env
	live     int
	closed   bool
}

func (s *Slot) Dir() string { return filepath.Dir(s.filename) }

func maxEnvs() int {
	return max(1, min(runtime.NumCPU(), 4))
}

func LoadSlot(name, source, filename string) ([]*scanner.Rule, *Slot, error) {
	if err := checkSlotName(name); err != nil {
		return nil, nil, err
	}
	prog, err := goja.Compile(filename, source, false)
	if err != nil {
		return nil, nil, loadFailure(name, err)
	}
	s := &Slot{name: name, filename: filename, prog: prog}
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

func loadFailure(name string, err error) error {
	if exc, ok := err.(*goja.Exception); ok {
		return fmt.Errorf("Failed to load rule slot '%s': %s: %s", name, excName(exc), excMessage(exc))
	}
	if errors.Is(err, errTimeout) {
		return fmt.Errorf("Failed to load rule slot '%s': Error: timed out", name)
	}
	return fmt.Errorf("Failed to load rule slot '%s': Error: %s", name, err.Error())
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
	return strings.TrimSpace(exc.String())
}

func unwrap(err error) error {
	if exc, ok := err.(*goja.Exception); ok {
		return fmt.Errorf("%s: %s", excName(exc), excMessage(exc))
	}
	if errors.Is(err, errTimeout) {
		return errTimeout
	}
	return err
}

// guarded runs fn with the interrupt timer armed; a timer that fired during
// the run is reported as a timeout so the env is never reused.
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
	err := e.guarded(loadTimeout, func() error {
		if _, err := rt.RunProgram(s.prog); err != nil {
			return unwrap(err)
		}
		rulesVal, err := rt.RunString("RULES")
		if err != nil {
			return unwrap(err)
		}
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
		rules, err = buildRules(e)
		return err
	})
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
	if exc, ok := r.(*goja.Exception); ok {
		return fmt.Errorf("%s: %s", excName(exc), excMessage(exc))
	}
	if err, ok := r.(error); ok {
		if errors.Is(err, errTimeout) {
			return errTimeout
		}
		return err
	}
	return fmt.Errorf("%v", r)
}
