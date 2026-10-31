package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

var homeDir, _ = os.UserHomeDir()

// version is set by release builds (-ldflags "-X main.version=v1.2.3");
// `go install ...@vX` builds fall back to the module version.
var version = "dev"

func versionString() string {
	if version == "dev" {
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			return bi.Main.Version
		}
	}
	return version
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*m = append(*m, p)
		}
	}
	return nil
}

type durFlag struct{ d *time.Duration }

func (f durFlag) String() string {
	if f.d == nil {
		return ""
	}
	return f.d.String()
}
func (f durFlag) Set(v string) error {
	if n, ok := strings.CutSuffix(v, "d"); ok {
		days, err := strconv.ParseFloat(n, 64)
		if err != nil {
			return err
		}
		*f.d = time.Duration(days * 24 * float64(time.Hour))
		return nil
	}
	d, err := time.ParseDuration(v)
	*f.d = d
	return err
}

func main() {
	homeDir = canonical(homeDir) // symlinked homes: match the canonical paths we scan
	initProtected()
	opt := &Options{MaxDepth: 10, WorktreeIdle: 24 * time.Hour, ArtifactIdle: 14 * 24 * time.Hour, Disabled: map[string]bool{}}
	var roots, disable multiFlag
	var only string
	list := flag.Bool("list", false, "print what was found and exit (no TUI, deletes nothing)")
	asJSON := flag.Bool("json", false, "like -list but JSON")
	dry := flag.Bool("dry-run", false, "go through the whole flow but delete nothing")
	showPlugins := flag.Bool("plugins", false, "list loaded language plugins and exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Var(&roots, "root", "project dir to scan (repeatable, comma separated; default: ~/Github, ~/code, ~/Projects, ...)")
	flag.Var(&disable, "disable", "plugin ids to disable (comma separated)")
	flag.StringVar(&only, "only", "", "limit to: worktrees,artifacts,caches")
	flag.IntVar(&opt.MaxDepth, "depth", opt.MaxDepth, "max directory depth below each root")
	flag.Var(durFlag{&opt.WorktreeIdle}, "worktree-idle", "suggest worktrees idle at least this long (e.g. 24h, 3d)")
	flag.Var(durFlag{&opt.ArtifactIdle}, "artifact-idle", "suggest dependency/build dirs untouched this long (e.g. 14d)")
	flag.BoolVar(&opt.NoGit, "no-git", false, "skip git status / ignore checks (faster, less safe)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "claude-cleaner: find and delete AI-agent worktrees, dependency/build dirs and caches.\n\nUsage: claude-cleaner [flags]\n\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nUser plugins: %s/*.json\n", userPluginDir())
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("claude-cleaner", versionString())
		return
	}
	for i, r := range roots {
		if strings.HasPrefix(r, "~") {
			continue // expandPath handles ~
		}
		if abs, err := filepath.Abs(r); err == nil {
			roots[i] = abs
		}
		if fi, err := os.Stat(roots[i]); err != nil || !fi.IsDir() {
			fmt.Fprintf(os.Stderr, "-root %s: not a directory\n", r)
			os.Exit(2)
		}
	}
	opt.ScanRoots = roots
	for _, d := range disable {
		opt.Disabled[d] = true
	}
	if only != "" {
		opt.NoWorktrees, opt.NoArtifacts, opt.NoCaches = true, true, true
		for _, k := range strings.Split(only, ",") {
			switch strings.TrimSpace(k) {
			case "worktrees", "worktree", "w":
				opt.NoWorktrees = false
			case "artifacts", "deps", "vendor", "a":
				opt.NoArtifacts = false
			case "caches", "cache", "c":
				opt.NoCaches = false
			default:
				fmt.Fprintf(os.Stderr, "unknown -only value %q\n", k)
				os.Exit(2)
			}
		}
	}

	plugins, errs := loadPlugins(opt.Disabled)
	for _, e := range errs {
		fmt.Fprintln(os.Stderr, "plugin error:", e)
	}
	if *showPlugins {
		printPlugins(plugins)
		return
	}
	if *list || *asJSON {
		runList(opt, plugins, *asJSON)
		return
	}
	m := newModel(opt, plugins, *dry)
	p := tea.NewProgram(m, tea.WithAltScreen())
	m.prog = p
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if r := m.run; r != nil && r.elapsed() > 0 {
		r.mu.Lock()
		ok, failed := r.Done-r.Failed, r.Failed
		r.mu.Unlock()
		verb := "Freed"
		if r.Dry {
			verb = "Dry run: would free"
		}
		fmt.Printf("%s %s from %d items in %s (%d failed).\n",
			verb, human(r.Prog.bytes.Load()), ok, r.elapsed().Round(time.Millisecond), failed)
	}
}

func printPlugins(plugins []*Plugin) {
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tNAME\tRULES\tCACHES\tSOURCE")
	for _, p := range plugins {
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%s\n", p.ID, p.Name, len(p.Rules), len(p.Caches), p.Source)
	}
	w.Flush()
}

func runList(opt *Options, plugins []*Plugin, asJSON bool) {
	start := time.Now()
	s := NewScanner(opt, plugins)
	items := s.Scan()
	scanDur := time.Since(start)
	var mu sync.Mutex
	done := make(chan struct{})
	s.Enrich(items, func(f func()) { mu.Lock(); f(); mu.Unlock() }, func() {}, func() { close(done) })
	<-done
	for _, it := range items {
		it.Selected = it.suggest(opt)
	}
	sortItems(items)
	if asJSON {
		type out struct {
			Kind, Group, Path, Project, Label, Risk string
			Size                                    int64
			Files                                   int64
			Modified                                time.Time
			Suggested                               bool
			Blocked                                 string   `json:",omitempty"`
			Warnings                                []string `json:",omitempty"`
			Note                                    string   `json:",omitempty"`
			Restore                                 string   `json:",omitempty"`
			CoveredBy                               string   `json:",omitempty"`
		}
		var o []out
		for _, it := range items {
			x := out{Kind: it.Kind.Section(), Group: it.Group, Path: it.Path, Project: it.Project, Label: it.Label,
				Risk: it.Risk.String(), Size: it.Size, Files: it.Files, Modified: it.ModTime, Suggested: it.Selected,
				Blocked: it.Blocked, Warnings: it.Warnings(), Note: it.Note, Restore: it.Restore}
			if it.Parent != nil {
				x.CoveredBy = it.Parent.Path
			}
			o = append(o, x)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(o)
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	var total, sugg int64
	section := Kind(-1)
	for _, it := range items {
		if it.Kind != section {
			section = it.Kind
			fmt.Fprintf(w, "\n== %s ==\t\t\t\t\t\n", section.Section())
		}
		mark := " "
		if it.Selected {
			mark = "*"
		}
		status := strings.Join(it.Warnings(), "; ")
		if it.Stale {
			status = "stale registration (dir gone)"
		}
		if it.Blocked != "" {
			status = "BLOCKED: " + it.Blocked
		}
		fmt.Fprintf(w, "%s %s\t%s\t%s\t%s\t%s\t%s\n", mark, it.Group, displayName(it), human(it.Size), ago(it.ModTime), it.Risk, status)
		if it.Parent == nil && it.Size > 0 {
			total += it.Size
		}
		if it.Selected && !it.covered() {
			sugg += max(it.Size, 0)
		}
	}
	w.Flush()
	fmt.Printf("\n%d items, %s reclaimable, %s suggested (*). %d dirs scanned in %s, enriched in %s.\n",
		len(items), human(total), human(sugg), s.Dirs.Load(), scanDur.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
}

func sortItems(items []*Item) {
	groupSize := map[string]int64{}
	for _, it := range items {
		groupSize[it.Group] += max(it.Size, 0)
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Group != b.Group {
			if groupSize[a.Group] != groupSize[b.Group] {
				return groupSize[a.Group] > groupSize[b.Group]
			}
			return a.Group < b.Group
		}
		if a.Size != b.Size {
			return a.Size > b.Size
		}
		return a.Path < b.Path
	})
}

func displayName(it *Item) string {
	switch it.Kind {
	case KindWorktree:
		return tildify(it.Path) + "  [" + it.Label + "]"
	case KindArtifact:
		return tildify(it.Path)
	}
	return tildify(it.Path)
}

func human(b int64) string {
	if b < 0 {
		return "…"
	}
	const u = 1000
	if b < u {
		return fmt.Sprintf("%d B", b)
	}
	f := float64(b)
	for _, s := range []string{"kB", "MB", "GB", "TB"} {
		f /= u
		if f < u {
			if f < 10 {
				return fmt.Sprintf("%.1f %s", f, s)
			}
			return fmt.Sprintf("%.0f %s", f, s)
		}
	}
	return fmt.Sprintf("%.0f PB", f/u)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d < 730*24*time.Hour:
		return fmt.Sprintf("%dmo", int(d.Hours()/24/30))
	}
	return fmt.Sprintf("%dy", int(d.Hours()/24/365))
}
