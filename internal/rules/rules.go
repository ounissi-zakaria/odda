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
	"github.com/ounissi-zakaria/odda/internal/scanner"
)

const (
	RuleFilename    = "rule.js"
	entryNameMax    = 120
	disabledDirName = "disabled"
)

var Scopes = []string{"project", "global"}

const RuleFileSkeleton = `// rule.js - one slot: a list of plain rule objects. See the rule skill.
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
	kind  string
	value string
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
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.ContainsRune(name, 0) {
		return errs.Param("Invalid rule slot name %q", name)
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
		return nil, errors.New(m.removeRefusal(name, scope))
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
	if err := m.rejectDisable(kind, value); err != nil {
		return nil, err
	}
	if err := addDisabledEntry(m.disabledDir, kind, value); err != nil {
		return nil, err
	}
	m.disabled[entry{kind, value}] = struct{}{}
	suppressed := []string{}
	for _, item := range m.iterRules() {
		if _, active := m.active[item.rule.ID]; active && m.coveredByEntry(kind, value, item.slot, item.rule) {
			suppressed = append(suppressed, item.rule.ID)
		}
	}
	if err := m.sync(); err != nil {
		return nil, err
	}
	return map[string]any{"disabled": true, "kind": kind, "value": value, "rules": suppressed}, nil
}

func (m *Manager) Enable(kind, value string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.disabled[entry{kind, value}]; !ok {
		return nil, m.enableRefusal(kind, value)
	}
	m.takeEntry(kind, value)
	restored := []string{}
	still := []string{}
	for _, item := range m.iterRules() {
		if _, active := m.active[item.rule.ID]; active {
			continue
		}
		if m.isCovered(item.slot, item.rule) {
			if m.coveredByEntry(kind, value, item.slot, item.rule) {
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

func (m *Manager) enableRefusal(kind, value string) error {
	for _, item := range m.iterRules() {
		holder, covered := m.coveringEntry(item.slot, item.rule)
		if !covered {
			continue
		}
		if kind == "id" && item.rule.ID == value {
			return fmt.Errorf("Rule id '%s' is not disabled by id (slot '%s' is disabled by name) — enable the slot with name='%s' to restore the rule", value, item.slot, item.slot)
		}
		if kind == "name" && item.slot == value && holder.kind == "id" {
			return fmt.Errorf("Rule slot '%s' is not disabled by name (rule '%s' is disabled by id) — enable that rule with id='%s' to restore it", value, item.rule.ID, item.rule.ID)
		}
	}
	return fmt.Errorf("%s '%s' is not disabled", label(kind), value)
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
					r["disabled_by"] = map[string]any{"kind": holder.kind, "value": holder.value}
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

func (m *Manager) removeRefusal(name, scope string) string {
	if scope == "project" && nameExists(m.dirs["global"], name) {
		return fmt.Sprintf("Rule slot '%s' is global (the config home's rules dir); pass scope='global' to remove it, or suppress it in this project with rule_disable(name='%s')", name, name)
	}
	if scope == "global" {
		return fmt.Sprintf("Rule slot '%s' not found in the global rules dir", name)
	}
	return fmt.Sprintf("Rule slot '%s' not found", name)
}

func (m *Manager) dropDanglingEntries(name string, ruleIDs []string) {
	if _, ok := m.disabled[entry{"name", name}]; ok {
		present := false
		for _, scope := range Scopes {
			if _, in := m.slots[scope][name]; in {
				present = true
			}
		}
		if !present {
			m.takeEntry("name", name)
		}
	}
	for _, id := range ruleIDs {
		if _, ok := m.disabled[entry{"id", id}]; ok {
			m.takeEntry("id", id)
		}
	}
}

func (m *Manager) takeEntry(kind, value string) {
	dropDisabledEntry(m.disabledDir, kind, value)
	delete(m.disabled, entry{kind, value})
}

func (m *Manager) rejectDisable(kind, value string) error {
	if _, ok := m.disabled[entry{kind, value}]; ok {
		return fmt.Errorf("%s '%s' is already disabled", label(kind), value)
	}
	covered := m.coveredRules(kind, value)
	if !m.targetExists(kind, value) {
		noun := "with id"
		if kind == "name" {
			noun = "slot named"
		}
		return fmt.Errorf("No rule %s '%s' is installed in either scope — see rule_list", noun, value)
	}
	if len(covered) > 0 {
		allInactive := true
		for _, item := range covered {
			if _, active := m.active[item.rule.ID]; active {
				allInactive = false
			}
		}
		if allInactive {
			via := ""
			for e := range m.disabled {
				if e.kind == "name" && e.value == covered[0].slot {
					via = e.value
					break
				}
			}
			msg := fmt.Sprintf("%s '%s' is already disabled", label(kind), value)
			if via != "" {
				msg += fmt.Sprintf(" (slot '%s' is disabled by name)", via)
			}
			return errors.New(msg)
		}
	}
	return nil
}

type ruleRef struct {
	scope string
	slot  string
	rule  *scanner.Rule
}

func (m *Manager) coveredRules(kind, value string) []ruleRef {
	var out []ruleRef
	for _, item := range m.iterRules() {
		if m.coveredByEntry(kind, value, item.slot, item.rule) {
			out = append(out, item)
		}
	}
	return out
}

func (m *Manager) targetExists(kind, value string) bool {
	if kind == "name" {
		for _, scope := range Scopes {
			if _, ok := m.slots[scope][value]; ok {
				return true
			}
		}
		return false
	}
	return len(m.coveredRules("id", value)) > 0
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
		if len(m.coveredRules(e.kind, e.value)) > 0 || m.targetExists(e.kind, e.value) {
			continue
		}
		var id, slot *string
		if e.kind == "name" {
			slot = &e.value
		} else {
			id = &e.value
		}
		rows = append(rows, row(slot, id, nil, nil, "disabled", "disable entry matches no installed rule"))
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
	if _, ok := m.disabled[entry{"name", slot}]; ok {
		return entry{"name", slot}, true
	}
	if _, ok := m.disabled[entry{"id", rule.ID}]; ok {
		return entry{"id", rule.ID}, true
	}
	return entry{}, false
}

func (m *Manager) isCovered(slot string, rule *scanner.Rule) bool {
	_, ok := m.coveringEntry(slot, rule)
	return ok
}

func (m *Manager) coveredByEntry(kind, value, slot string, rule *scanner.Rule) bool {
	if kind == "name" {
		return value == slot
	}
	return value == rule.ID
}

func label(kind string) string {
	if kind == "name" {
		return "Rule slot"
	}
	return "Rule id"
}

func (m *Manager) rejectIDCollisions(scope, name string, rules []*scanner.Rule) error {
	seen := map[string]bool{}
	for _, rule := range rules {
		if seen[rule.ID] {
			return fmt.Errorf("Rule id '%s' is defined twice in rule slot '%s'; rule ids must be unique", rule.ID, name)
		}
		seen[rule.ID] = true
		for _, other := range m.iterRules() {
			if other.scope == scope && other.slot == name {
				continue
			}
			if other.rule.ID == rule.ID {
				return errors.New(collisionMessage(rule.ID, other.scope, other.slot))
			}
		}
	}
	return nil
}

func collisionMessage(ruleID, scope, slot string) string {
	if scope == "project" {
		return fmt.Sprintf("Rule id '%s' is already registered by rule slot '%s'; remove that slot or choose a different id", ruleID, slot)
	}
	return fmt.Sprintf("Rule id '%s' is already registered by rule slot '%s' in the global rules dir; rule ids are unique across both scopes — choose a different id", ruleID, slot)
}

func entryFilename(kind, value string) string {
	quoted := quoteAll(value)
	if len(quoted) <= entryNameMax {
		return fmt.Sprintf("%s--%s", kind, quoted)
	}
	sum := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%s--=%s", kind, hex.EncodeToString(sum[:]))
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

func entryPath(disabledDir, kind, value string) string {
	return filepath.Join(disabledDir, entryFilename(kind, value))
}

func addDisabledEntry(disabledDir, kind, value string) error {
	path := entryPath(disabledDir, kind, value)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"kind": kind, "value": value})
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), "tmp-"+filepath.Base(path))
	if err := os.WriteFile(tmp, append(payload, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func dropDisabledEntry(disabledDir, kind, value string) {
	os.Remove(entryPath(disabledDir, kind, value))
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
		entries[entry{kind, value}] = struct{}{}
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
