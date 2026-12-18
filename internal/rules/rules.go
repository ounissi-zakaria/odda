// See ADR-0036, ADR-0044, ADR-0049.
package rules

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/paths"
	"github.com/ounissi-zakaria/odda/internal/scanner"
)

const (
	RuleFilename    = "rule.js"
	entryNameMax    = 120
	disabledDirName = "disabled"
)

var Scopes = []string{"project", "global"}

const RuleFileSkeleton = `// rule.js - one slot: a list of plain rule objects. See skill://odda/rule.md.
const RULES = [
    {
        id: "example.marker",  // permanent, globally unique rule id
        severity: Severity.MEDIUM,  // info | low | medium | high | critical
        title: "One-line title carried onto each finding",
        body_patterns: [String.raw` + "`regex-matched-against-the-stored-response-body`" + `],
        // Other match kinds (each match becomes one evidence entry):
        // header_patterns - stored response header lines ("Name: value")
        // request_query_patterns - request URL query parameter names
        // request_header_patterns - stored request header lines
        // ast: [{query: "<tree-sitter query>", capture: "name", pattern: "<regex>"}]
        // dom: [{selector: "<css>", attribute: "src", pattern: "<regex>"}]
        // json: [{path: "a.b[*].c", pattern: "<regex>"}]
        // Optional gates - a flow must pass every gate that is set:
        // schemes: ["http", "https"],  // request schemes only
        // statuses: [200, 404],  // response status codes only
        // content_types: ["text/html"],  // content-type prefixes only
        // browser_only: false,  // true: browser-driven flows only
        // request_browser_only: false,  // true: request-side matchers see
        //   // browser-driven flows only
        // refs: ["CWE-200"],  // carried onto findings
        // body_corpus: [compile_pattern(String.raw` + "`...`" + `)],  // dataset rules
        // scan(view, bodySpans) { return null; }  // null = declarative path
    },
];
`

type slotState struct {
	rules []*scanner.Rule
	slot  *Slot
	err   string
}

type entry struct {
	kind  disableKind
	value string
}

type disableKind string

const (
	byName disableKind = "name"
	byID   disableKind = "id"
)

func (k disableKind) entry(value string) entry { return entry{kind: k, value: value} }

func (k disableKind) label() string {
	if k == byName {
		return "Rule slot"
	}
	return "Rule id"
}

func (k disableKind) covers(value string, item ruleRef) bool {
	if k == byName {
		return value == item.slot
	}
	return value == item.rule.ID
}

func (k disableKind) installed(m *Manager, value string) bool {
	if k == byName {
		for _, scope := range Scopes {
			if _, ok := m.slots[scope][value]; ok {
				return true
			}
		}
		return false
	}
	return len(m.coveredRules(k, value)) > 0
}

func (k disableKind) missing(value string) error {
	if k == byName {
		return errs.Param("No rule slot named '%s' is installed in either scope — see rule_list", value)
	}
	return errs.Param("No rule with id '%s' is installed in either scope — see rule_list", value)
}

func (k disableKind) heldRefusal(value string, item ruleRef) error {
	if k == byName {
		return errs.Param("Rule slot '%s' is not disabled by name (rule '%s' is disabled by id) — enable that rule with id='%s' to restore it", value, item.rule.ID, item.rule.ID)
	}
	return errs.Param("Rule id '%s' is not disabled by id (slot '%s' is disabled by name) — enable the slot with name='%s' to restore the rule", value, item.slot, item.slot)
}

func (k disableKind) orphanRow(value string) map[string]any {
	var slot, id *string
	if k == byName {
		slot = &value
	} else {
		id = &value
	}
	return row(slot, id, nil, nil, "disabled", "disable entry matches no installed rule")
}

var logger = log.New(os.Stderr, "odda rule slot: ", log.LstdFlags)

type Manager struct {
	mu          sync.Mutex
	scanner     *scanner.Scanner
	dirs        map[string]string
	disabledDir string
	slots       map[string]map[string]*slotState
	disabled    map[entry]struct{}
	active      map[string]*scanner.Rule
}

func NewManager(cfgHome, dataDir string, s *scanner.Scanner) *Manager {
	dirs := map[string]string{}
	for _, scope := range Scopes {
		switch scope {
		case "global":
			dirs[scope] = filepath.Join(cfgHome, "rules")
		default:
			dirs[scope] = filepath.Join(dataDir, "rules")
		}
	}
	slots := map[string]map[string]*slotState{}
	for _, scope := range Scopes {
		slots[scope] = map[string]*slotState{}
	}
	return &Manager{
		scanner:     s,
		dirs:        dirs,
		disabledDir: filepath.Join(dataDir, "scanner", disabledDirName),
		slots:       slots,
		disabled:    map[entry]struct{}{},
		active:      map[string]*scanner.Rule{},
	}
}

func SetLogger(l *log.Logger) {
	if l != nil {
		logger = l
	}
}

func rulePath(rulesDir, name string) string {
	return filepath.Join(rulesDir, name, RuleFilename)
}

func checkSlotName(name string) error {
	if !paths.IsSingleSegment(name) {
		return errs.Param("Invalid rule slot name %q: a slot name is a single directory name — no '/' or '\\', and not empty, '.', or '..'", name)
	}
	return nil
}

func fsErr(err error, root string) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		if rel, rerr := filepath.Rel(root, pe.Path); rerr == nil && !strings.HasPrefix(rel, "..") {
			pe.Path = filepath.Join("<rules dir>", rel)
		}
	}
	return errs.Param("%s", err)
}

func installSource(rulesDir, name, source string) (string, error) {
	path := rulePath(rulesDir, name)
	if err := os.RemoveAll(filepath.Dir(path)); err != nil {
		return "", fsErr(err, rulesDir)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fsErr(err, rulesDir)
	}
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		return "", fsErr(err, rulesDir)
	}
	return path, nil
}

func slotRelative(name string) (string, bool) {
	if filepath.IsAbs(name) {
		return "", false
	}
	clean := filepath.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", false
	}
	return clean, true
}

func resolveAssets(file string, assets []string) ([]string, error) {
	if len(assets) == 0 {
		return nil, nil
	}
	if file == "" {
		return nil, errs.Param("assets needs file=<path>: datasets are copied from next to the rule file")
	}
	var out []string
	seen := map[string]bool{}
	for _, name := range assets {
		clean, inside := slotRelative(name)
		if !inside || clean == "." {
			return nil, errs.Param("asset '%s' must be a relative path inside the rule file's directory", name)
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		info, err := os.Stat(filepath.Join(filepath.Dir(file), clean))
		if err != nil || !info.Mode().IsRegular() {
			return nil, errs.Param("asset '%s' not found next to %s", name, file)
		}
		out = append(out, clean)
	}
	return out, nil
}

func missingAssets(read, listed []string) []string {
	var missing []string
	for _, name := range read {
		if !slices.Contains(listed, name) && !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}
	return missing
}

func joinQuoted(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = "'" + name + "'"
	}
	return strings.Join(quoted, ", ")
}

func installAssets(rulesDir, name, file string, assets []string) ([]string, error) {
	copied := []string{}
	for _, asset := range assets {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(file), asset))
		if err != nil {
			return nil, errs.Param("%s", err)
		}
		dst := filepath.Join(rulesDir, name, asset)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, fsErr(err, rulesDir)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return nil, fsErr(err, rulesDir)
		}
		copied = append(copied, asset)
	}
	return copied, nil
}

func removeSource(rulesDir, name string) error {
	d := filepath.Join(rulesDir, name)
	if _, err := os.Lstat(d); err != nil {
		if os.IsNotExist(err) {
			return errs.Param("Rule slot '%s' not found", name)
		}
		return fsErr(err, rulesDir)
	}
	if err := os.RemoveAll(d); err != nil {
		return fsErr(err, rulesDir)
	}
	return nil
}

type slotInfo struct {
	name string
	size int64
}

func listSlots(rulesDir string) []slotInfo {
	entries, err := os.ReadDir(rulesDir)
	if err != nil {
		return nil
	}
	var slots []slotInfo
	for _, e := range entries {
		if info, err := os.Stat(filepath.Join(rulesDir, e.Name())); err != nil || !info.IsDir() {
			continue
		}
		info, err := os.Stat(filepath.Join(rulesDir, e.Name(), RuleFilename))
		if err != nil {
			continue
		}
		slots = append(slots, slotInfo{name: e.Name(), size: info.Size()})
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i].name < slots[j].name })
	return slots
}

func nameExists(rulesDir, name string) bool {
	_, err := os.Stat(rulePath(rulesDir, name))
	return err == nil
}

func (m *Manager) NameExists(name, scope string) bool {
	return nameExists(m.dirs[scope], name)
}

func (m *Manager) Install(name, source, file string, assets []string, scope string, force bool) (map[string]any, error) {
	if err := checkSlotName(name); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !force && nameExists(m.dirs[scope], name) {
		return nil, errs.Param("Rule slot '%s' already installed. Use force to overwrite.", name)
	}
	assets, err := resolveAssets(file, assets)
	if err != nil {
		return nil, err
	}
	path := rulePath(m.dirs[scope], name)
	assetDir := ""
	if file != "" {
		assetDir = filepath.Dir(file)
	}
	rules, slot, err := LoadSlotFrom(name, source, path, assetDir)
	if err != nil {
		return nil, errs.Param("%s\nA rule file must look like:\n%s", err.Error(), RuleFileSkeleton)
	}
	slot.dir = filepath.Dir(path)
	if missing := missingAssets(slot.datasets, assets); len(missing) > 0 {
		slot.Close()
		noun, pronoun := "dataset", "it"
		if len(missing) > 1 {
			noun, pronoun = "datasets", "them"
		}
		return nil, errs.Param("Rule slot '%s' reads %s %s at load; list %s in assets to copy %s into the slot", name, noun, joinQuoted(missing), joinQuoted(missing), pronoun)
	}
	if err := m.rejectIDCollisions(scope, name, rules); err != nil {
		slot.Close()
		return nil, errs.Param("%s", err)
	}
	if _, err := installSource(m.dirs[scope], name, source); err != nil {
		slot.Close()
		return nil, err
	}
	copied := []string{}
	if file != "" {
		if copied, err = installAssets(m.dirs[scope], name, file, assets); err != nil {
			slot.Close()
			return nil, err
		}
	}
	if prev, ok := m.slots[scope][name]; ok && prev.slot != nil {
		prev.slot.Close()
	}
	m.slots[scope][name] = &slotState{rules: rules, slot: slot}
	if err := m.sync(); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fsErr(err, m.dirs[scope])
	}
	ids := make([]string, len(rules))
	for i, r := range rules {
		ids[i] = r.ID
	}
	return map[string]any{"name": name, "scope": scope, "size": info.Size(), "rules": ids, "assets": copied}, nil
}

func (m *Manager) Remove(name, scope string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if checkSlotName(name) != nil || !nameExists(m.dirs[scope], name) {
		return nil, m.removeRefusal(name, scope)
	}
	state := m.slots[scope][name]
	removed := []string{}
	if state != nil {
		for _, r := range state.rules {
			removed = append(removed, r.ID)
		}
		if state.slot != nil {
			state.slot.Close()
		}
	}
	if err := removeSource(m.dirs[scope], name); err != nil {
		return nil, err
	}
	delete(m.slots[scope], name)
	m.dropDanglingEntries(name, removed)
	if err := m.sync(); err != nil {
		return nil, err
	}
	return map[string]any{"name": name, "scope": scope, "removed": true, "rules": removed}, nil
}

func (m *Manager) Disable(kind, value string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := disableKind(kind)
	if err := m.rejectDisable(k, value); err != nil {
		return nil, err
	}
	e := k.entry(value)
	if err := addDisabledEntry(m.disabledDir, e); err != nil {
		return nil, err
	}
	m.disabled[e] = struct{}{}
	disabled := []string{}
	for _, item := range m.iterRules() {
		if _, active := m.active[item.rule.ID]; active && k.covers(value, item) {
			disabled = append(disabled, item.rule.ID)
		}
	}
	if err := m.sync(); err != nil {
		return nil, err
	}
	return map[string]any{"disabled": true, "kind": kind, "value": value, "rules": disabled}, nil
}

func (m *Manager) Enable(kind, value string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := disableKind(kind)
	e := k.entry(value)
	if !m.held(e) {
		return nil, m.enableRefusal(k, value)
	}
	m.takeEntry(e)
	restored := []string{}
	still := []string{}
	for _, item := range m.iterRules() {
		if _, active := m.active[item.rule.ID]; active {
			continue
		}
		if m.isCovered(item.slot, item.rule) {
			if k.covers(value, item) {
				still = append(still, item.rule.ID)
			}
			continue
		}
		restored = append(restored, item.rule.ID)
	}
	if err := m.sync(); err != nil {
		return nil, err
	}
	return map[string]any{"enabled": true, "kind": kind, "value": value, "rules": restored, "still_disabled": still}, nil
}

func (m *Manager) enableRefusal(kind disableKind, value string) error {
	for _, item := range m.coveredRules(kind, value) {
		if m.isCovered(item.slot, item.rule) {
			return kind.heldRefusal(value, item)
		}
	}
	return errs.Param("%s '%s' is not disabled", kind.label(), value)
}

func (m *Manager) List() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := []map[string]any{}
	for _, scope := range Scopes {
		for _, name := range sortedKeys(m.slots[scope]) {
			state := m.slots[scope][name]
			if state.err != "" {
				rows = append(rows, row(&name, nil, nil, &scope, "failed", state.err))
				continue
			}
			for _, rule := range state.rules {
				sev := string(rule.Severity)
				holder, covered := m.coveringEntry(name, rule)
				stateName := "active"
				if covered {
					stateName = "disabled"
				}
				r := row(&name, &rule.ID, &sev, &scope, stateName, nil)
				if covered {
					r["disabled_by"] = map[string]any{"kind": string(holder.kind), "value": holder.value}
				}
				rows = append(rows, r)
			}
		}
	}
	rows = append(rows, m.orphanRows()...)
	return rows
}

func (m *Manager) RestoreOnBoot() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var failures []string
	for i := len(Scopes) - 1; i >= 0; i-- {
		scope := Scopes[i]
		for _, info := range listSlots(m.dirs[scope]) {
			name := info.name
			path := rulePath(m.dirs[scope], name)
			source, err := os.ReadFile(path)
			if err == nil {
				var rules []*scanner.Rule
				var slot *Slot
				rules, slot, err = LoadSlot(name, string(source), path)
				if err == nil {
					err = m.rejectIDCollisions(scope, name, rules)
				}
				if err == nil {
					m.slots[scope][name] = &slotState{rules: rules, slot: slot}
					logger.Printf("Restored %s rule slot '%s' (%d rule(s))", scope, name, len(rules))
					continue
				}
				if slot != nil {
					slot.Close()
				}
			}
			m.slots[scope][name] = &slotState{err: err.Error()}
			msg := fmt.Sprintf("Skipping %s rule slot '%s' on boot (load failed: %s)", scope, name, err)
			logger.Printf("%s", msg)
			failures = append(failures, msg)
		}
	}
	m.disabled = loadDisabledEntries(m.disabledDir, m)
	m.active = m.desired()
	if len(m.active) > 0 {
		if err := m.scanner.Register(m.ruleList(m.active)...); err != nil {
			logger.Printf("ERROR scanner rejected restored rules: %s", err)
		}
	}
	return failures
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, scope := range Scopes {
		for _, state := range m.slots[scope] {
			if state.slot != nil {
				state.slot.Close()
			}
		}
	}
}

func row(slot, id, severity, scope *string, state string, errText any) map[string]any {
	return map[string]any{"slot": slot, "id": id, "severity": severity, "scope": scope, "state": state, "error": errText}
}

func (m *Manager) removeRefusal(name, scope string) error {
	if scope == "project" && nameExists(m.dirs["global"], name) {
		return errs.Param("Rule slot '%s' is global (the config home's rules dir); pass scope='global' to remove it, or disable it in this project with rule_disable(name='%s')", name, name)
	}
	if scope == "global" {
		return errs.Param("Rule slot '%s' not found in the global rules dir — see rule_list", name)
	}
	return errs.Param("Rule slot '%s' not found in the project rules dir — see rule_list", name)
}

func (m *Manager) dropDanglingEntries(name string, ruleIDs []string) {
	if e := byName.entry(name); m.held(e) {
		present := false
		for _, scope := range Scopes {
			if _, in := m.slots[scope][name]; in {
				present = true
			}
		}
		if !present {
			m.takeEntry(e)
		}
	}
	for _, id := range ruleIDs {
		if e := byID.entry(id); m.held(e) {
			m.takeEntry(e)
		}
	}
}

func (m *Manager) held(e entry) bool {
	_, ok := m.disabled[e]
	return ok
}

func (m *Manager) takeEntry(e entry) {
	dropDisabledEntry(m.disabledDir, e)
	delete(m.disabled, e)
}

func (m *Manager) rejectDisable(kind disableKind, value string) error {
	if m.held(kind.entry(value)) {
		return errs.Param("%s '%s' is already disabled", kind.label(), value)
	}
	covered := m.coveredRules(kind, value)
	if !kind.installed(m, value) {
		return kind.missing(value)
	}
	if len(covered) == 0 || m.anyActive(covered) {
		return nil
	}
	if slot := covered[0].slot; m.held(byName.entry(slot)) {
		return errs.Param("%s '%s' is already disabled (slot '%s' is disabled by name)", kind.label(), value, slot)
	}
	return errs.Param("%s '%s' is already disabled", kind.label(), value)
}

func (m *Manager) anyActive(items []ruleRef) bool {
	for _, item := range items {
		if _, active := m.active[item.rule.ID]; active {
			return true
		}
	}
	return false
}

type ruleRef struct {
	scope string
	slot  string
	rule  *scanner.Rule
}

func (m *Manager) coveredRules(kind disableKind, value string) []ruleRef {
	var out []ruleRef
	for _, item := range m.iterRules() {
		if kind.covers(value, item) {
			out = append(out, item)
		}
	}
	return out
}

func (m *Manager) orphanRows() []map[string]any {
	rows := []map[string]any{}
	entries := make([]entry, 0, len(m.disabled))
	for e := range m.disabled {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].kind != entries[j].kind {
			return entries[i].kind < entries[j].kind
		}
		return entries[i].value < entries[j].value
	})
	for _, e := range entries {
		if len(m.coveredRules(e.kind, e.value)) > 0 || e.kind.installed(m, e.value) {
			continue
		}
		rows = append(rows, e.kind.orphanRow(e.value))
	}
	return rows
}

func (m *Manager) sync() error {
	desired := m.desired()
	var dropped []string
	for id := range m.active {
		if _, ok := desired[id]; !ok {
			dropped = append(dropped, id)
		}
	}
	var added []*scanner.Rule
	for _, item := range m.iterRules() {
		rule, ok := desired[item.rule.ID]
		if !ok {
			continue
		}
		if cur, ok := m.active[item.rule.ID]; !ok || cur != rule {
			added = append(added, rule)
		}
	}
	if len(dropped) > 0 {
		m.scanner.Deregister(dropped...)
	}
	if len(added) > 0 {
		if err := m.scanner.Register(added...); err != nil {
			return err
		}
	}
	m.active = desired
	return nil
}

func (m *Manager) ruleList(rules map[string]*scanner.Rule) []*scanner.Rule {
	out := make([]*scanner.Rule, 0, len(rules))
	for _, item := range m.iterRules() {
		if r, ok := rules[item.rule.ID]; ok && r == item.rule {
			out = append(out, r)
		}
	}
	return out
}

func (m *Manager) desired() map[string]*scanner.Rule {
	out := map[string]*scanner.Rule{}
	for _, item := range m.iterRules() {
		if !m.isCovered(item.slot, item.rule) {
			out[item.rule.ID] = item.rule
		}
	}
	return out
}

func (m *Manager) iterRules() []ruleRef {
	var out []ruleRef
	for _, scope := range Scopes {
		for _, name := range sortedKeys(m.slots[scope]) {
			state := m.slots[scope][name]
			if state.err != "" {
				continue
			}
			for _, rule := range state.rules {
				out = append(out, ruleRef{scope: scope, slot: name, rule: rule})
			}
		}
	}
	return out
}

func (m *Manager) coveringEntry(slot string, rule *scanner.Rule) (entry, bool) {
	if e := byName.entry(slot); m.held(e) {
		return e, true
	}
	if e := byID.entry(rule.ID); m.held(e) {
		return e, true
	}
	return entry{}, false
}

func (m *Manager) isCovered(slot string, rule *scanner.Rule) bool {
	_, ok := m.coveringEntry(slot, rule)
	return ok
}

func (m *Manager) rejectIDCollisions(scope, name string, rules []*scanner.Rule) error {
	seen := map[string]bool{}
	for _, rule := range rules {
		if seen[rule.ID] {
			return errs.Param("Rule id '%s' is defined twice in rule slot '%s'; rule ids must be unique", rule.ID, name)
		}
		seen[rule.ID] = true
		for _, other := range m.iterRules() {
			if other.scope == scope && other.slot == name {
				continue
			}
			if other.rule.ID == rule.ID {
				return collisionRefusal(rule.ID, other.scope, other.slot)
			}
		}
	}
	return nil
}

func collisionRefusal(ruleID, scope, slot string) error {
	if scope == "project" {
		return errs.Param("Rule id '%s' is already registered by rule slot '%s'; remove that slot or choose a different id", ruleID, slot)
	}
	return errs.Param("Rule id '%s' is already registered by rule slot '%s' in the global rules dir; rule ids are unique across both scopes — choose a different id", ruleID, slot)
}

func entryFilename(e entry) string {
	quoted := quoteAll(e.value)
	if len(quoted) <= entryNameMax {
		return fmt.Sprintf("%s--%s", e.kind, quoted)
	}
	sum := sha256.Sum256([]byte(e.value))
	return fmt.Sprintf("%s--=%s", e.kind, hex.EncodeToString(sum[:]))
}

const hexDigits = "0123456789ABCDEF"

func quoteAll(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&15])
	}
	return b.String()
}

func entryPath(disabledDir string, e entry) string {
	return filepath.Join(disabledDir, entryFilename(e))
}

func addDisabledEntry(disabledDir string, e entry) error {
	path := entryPath(disabledDir, e)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"kind": string(e.kind), "value": e.value})
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), "tmp-"+filepath.Base(path))
	if err := os.WriteFile(tmp, append(payload, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func dropDisabledEntry(disabledDir string, e entry) {
	os.Remove(entryPath(disabledDir, e))
}

func loadDisabledEntries(disabledDir string, m *Manager) map[entry]struct{} {
	entries := map[entry]struct{}{}
	items, err := os.ReadDir(disabledDir)
	if err != nil {
		return entries
	}
	for _, item := range items {
		if item.IsDir() || strings.HasPrefix(item.Name(), "tmp-") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(disabledDir, item.Name()))
		if err != nil {
			logger.Printf("ERROR Skipping corrupt disable entry '%s'", item.Name())
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			logger.Printf("ERROR Skipping corrupt disable entry '%s'", item.Name())
			continue
		}
		kind, kOK := doc["kind"].(string)
		value, vOK := doc["value"].(string)
		if _, hasKind := doc["kind"]; !hasKind {
			kOK = false
		}
		if _, hasValue := doc["value"]; !hasValue {
			vOK = false
		}
		if !kOK || !vOK {
			logger.Printf("ERROR Skipping disable entry '%s': kind/value must be strings", item.Name())
			continue
		}
		entries[disableKind(kind).entry(value)] = struct{}{}
	}
	return entries
}

func sortedKeys(m map[string]*slotState) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
