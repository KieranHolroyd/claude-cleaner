package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// A plugin describes one language ecosystem: directory rules that match
// regenerable project artifacts, and optional global caches.
//
// Rule matching: the last path component is matched by exact name or glob;
// earlier components must equal the ancestor dir names ("vendor/bundle").
// Markers are checked in the TOP directory of the path (the dir containing
// "vendor"): `markers` = any-of, `markers_all` = all-of, `not_markers` = none-of.
// Markers containing "/" are looked up on disk relative to the top dir
// ("ProjectSettings/ProjectVersion.txt"). `contains` = any-of entries that
// must exist inside the matched dir itself. Globs use filepath.Match syntax.

//go:embed plugins/*.json
var builtinPlugins embed.FS

type Risk int

const (
	RiskLow Risk = iota
	RiskMedium
	RiskHigh
)

func (r Risk) String() string {
	return [...]string{"low", "medium", "high"}[r]
}

func (r *Risk) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	switch strings.ToLower(s) {
	case "low", "":
		*r = RiskLow
	case "medium", "med":
		*r = RiskMedium
	case "high":
		*r = RiskHigh
	default:
		return fmt.Errorf("unknown risk %q", s)
	}
	return nil
}

func (r Risk) MarshalJSON() ([]byte, error) { return json.Marshal(r.String()) }

type Rule struct {
	Path       string   `json:"path"`
	Markers    []string `json:"markers,omitempty"`
	MarkersAll []string `json:"markers_all,omitempty"`
	NotMarkers []string `json:"not_markers,omitempty"`
	Contains   []string `json:"contains,omitempty"` // any-of, inside the matched dir (e.g. pyvenv.cfg)
	Risk       Risk     `json:"risk"`
	Default    bool     `json:"default"`
	Restore    string   `json:"restore,omitempty"`
	Note       string   `json:"note,omitempty"`

	plugin *Plugin
	parts  []string
}

type CacheRule struct {
	Path   string `json:"path"`
	Clean  string `json:"clean,omitempty"`
	SafeRm bool   `json:"safe_rm"`
	Risk   Risk   `json:"risk"`
	Note   string `json:"note,omitempty"`

	plugin *Plugin
}

type Plugin struct {
	ID     string      `json:"id"`
	Name   string      `json:"name"`
	Rules  []*Rule     `json:"rules"`
	Caches []CacheRule `json:"caches,omitempty"`
	Source string      `json:"-"`
}

type pluginFile struct {
	Plugins []*Plugin `json:"plugins"`
}

func userPluginDir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "claude-cleaner", "plugins")
	}
	return filepath.Join(homeDir, ".config", "claude-cleaner", "plugins")
}

// loadPlugins merges builtin plugins with user plugins. A user plugin with
// the same id replaces the builtin one entirely.
func loadPlugins(disabled map[string]bool) ([]*Plugin, []error) {
	byID := map[string]*Plugin{}
	var order []string
	var errs []error
	add := func(src string, data []byte) {
		var pf pluginFile
		if err := json.Unmarshal(data, &pf); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", src, err))
			return
		}
		for _, p := range pf.Plugins {
			if p == nil {
				continue
			}
			if p.ID == "" {
				errs = append(errs, fmt.Errorf("%s: plugin without id", src))
				continue
			}
			p.Source = src
			if _, ok := byID[p.ID]; !ok {
				order = append(order, p.ID)
			}
			byID[p.ID] = p
		}
	}
	entries, _ := fs.ReadDir(builtinPlugins, "plugins")
	for _, e := range entries {
		b, _ := builtinPlugins.ReadFile("plugins/" + e.Name())
		add("builtin:"+e.Name(), b)
	}
	if files, _ := filepath.Glob(filepath.Join(userPluginDir(), "*.json")); len(files) > 0 {
		sort.Strings(files)
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			add(f, b)
		}
	}
	var out []*Plugin
	for _, id := range order {
		p := byID[id]
		if disabled[id] {
			continue
		}
		if p.Name == "" {
			p.Name = id
		}
		rules := p.Rules[:0]
		for _, r := range p.Rules {
			if r == nil || strings.Trim(r.Path, "/") == "" {
				errs = append(errs, fmt.Errorf("plugin %s: rule with empty path skipped", id))
				continue
			}
			r.plugin = p
			r.parts = splitPath(r.Path)
			bad := false
			for _, part := range r.parts {
				if _, err := filepath.Match(part, ""); err != nil || part == "" || part == "." || part == ".." {
					bad = true
				}
			}
			if bad {
				errs = append(errs, fmt.Errorf("plugin %s: bad pattern %q skipped", id, r.Path))
				continue
			}
			rules = append(rules, r)
		}
		p.Rules = rules
		caches := p.Caches[:0]
		for _, c := range p.Caches {
			if strings.TrimSpace(c.Path) == "" {
				errs = append(errs, fmt.Errorf("plugin %s: cache with empty path skipped", id))
				continue
			}
			caches = append(caches, c)
		}
		p.Caches = caches
		for i := range p.Caches {
			p.Caches[i].plugin = p
		}
		out = append(out, p)
	}
	return out, errs
}

func splitPath(p string) []string { return strings.Split(strings.Trim(p, "/"), "/") }

func isGlob(s string) bool { return strings.ContainsAny(s, "*?[") }

// matcher indexes rules by their final path component.
type matcher struct {
	exact map[string][]*Rule
	globs []*Rule
}

func newMatcher(plugins []*Plugin) *matcher {
	m := &matcher{exact: map[string][]*Rule{}}
	for _, p := range plugins {
		for _, r := range p.Rules {
			last := r.parts[len(r.parts)-1]
			if isGlob(last) {
				m.globs = append(m.globs, r)
			} else {
				m.exact[last] = append(m.exact[last], r)
			}
		}
	}
	return m
}

// frame is a directory being walked; names holds its entry names so marker
// checks against ancestors are map lookups.
type frame struct {
	path   string
	name   string
	parent *frame
	names  map[string]struct{}
	list   []string
}

func (f *frame) has(pattern string) bool {
	if strings.Contains(pattern, "/") {
		return pathExists(f.path + "/" + pattern)
	}
	if !isGlob(pattern) {
		_, ok := f.names[pattern]
		return ok
	}
	for _, n := range f.list {
		if ok, _ := filepath.Match(pattern, n); ok {
			return true
		}
	}
	return false
}

// match returns the first rule that matches child `name` of dir frame f.
func (m *matcher) match(f *frame, name string) *Rule {
	if rs, ok := m.exact[name]; ok {
		for _, r := range rs {
			if r.matchesAt(f) && r.containsOK(f.path+"/"+name) {
				return r
			}
		}
	}
	for _, r := range m.globs {
		if ok, _ := filepath.Match(r.parts[len(r.parts)-1], name); ok && r.matchesAt(f) && r.containsOK(f.path+"/"+name) {
			return r
		}
	}
	return nil
}

func (r *Rule) matchesAt(f *frame) bool {
	top := f
	for i := len(r.parts) - 2; i >= 0; i-- {
		if top == nil {
			return false
		}
		if ok, _ := filepath.Match(r.parts[i], top.name); !ok {
			return false
		}
		top = top.parent
	}
	if top == nil || top.names == nil {
		return false
	}
	if len(r.Markers) > 0 {
		found := false
		for _, mk := range r.Markers {
			if top.has(mk) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for _, mk := range r.MarkersAll {
		if !top.has(mk) {
			return false
		}
	}
	for _, mk := range r.NotMarkers {
		if top.has(mk) {
			return false
		}
	}
	return true
}

func pathExists(p string) bool {
	if isGlob(p) {
		m, _ := filepath.Glob(p)
		return len(m) > 0
	}
	_, err := os.Lstat(p)
	return err == nil
}

// containsOK checks the rule's `contains` requirement against the candidate.
func (r *Rule) containsOK(dir string) bool {
	if len(r.Contains) == 0 {
		return true
	}
	for _, c := range r.Contains {
		if pathExists(dir + "/" + c) {
			return true
		}
	}
	return false
}
