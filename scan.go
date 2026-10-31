package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

const trashPrefix = ".claude-cleaner-trash-"

type Options struct {
	ScanRoots    []string
	MaxDepth     int
	WorktreeIdle time.Duration
	ArtifactIdle time.Duration
	NoWorktrees  bool
	NoArtifacts  bool
	NoCaches     bool
	NoGit        bool
	Disabled     map[string]bool
}

// aiApp maps worktree locations to the tool that created them.
type aiApp struct {
	name  string
	roots []string // dirs walked for worktrees (relative to $HOME unless absolute)
	marks []string // path substrings identifying the app's worktrees
}

var aiApps = []aiApp{
	{"Claude Code", []string{".claude/worktrees"}, []string{"/.claude/worktrees/"}},
	{"Codex", []string{".codex/worktrees"}, []string{"/.codex/worktrees/"}},
	{"Cursor", []string{".cursor/worktrees"}, []string{"/.cursor/worktrees/"}},
	{"T3 Code", []string{".t3/worktrees"}, []string{"/.t3/worktrees/", "/.t3-worktrees/"}},
	{"Conductor", []string{"conductor/workspaces", ".conductor"}, []string{"/conductor/workspaces/", "/.conductor/"}},
	{"Superset", []string{".superset/worktrees"}, []string{"/.superset/worktrees/"}},
	{"Windsurf", []string{".windsurf/worktrees", ".codeium/windsurf/worktrees"}, []string{"/.windsurf/worktrees/", "/windsurf/worktrees/"}},
	{"Claude Squad", []string{".claude-squad/worktrees"}, []string{"/.claude-squad/worktrees/"}},
	{"Vibe Kanban", []string{"$TMPDIR/vibe-kanban/worktrees"}, []string{"/vibe-kanban/worktrees/", "/.vibe-kanban-workspaces/"}},
	{"Crystal", []string{".crystal/worktrees"}, []string{"/.crystal/worktrees/"}},
	{"Gemini / Antigravity", []string{".gemini/worktrees", ".gemini/antigravity/worktrees"}, []string{"/.gemini/"}},
	{"opencode", []string{".local/share/opencode/worktree"}, []string{"/opencode/worktree"}},
	{"Sculptor", []string{".sculptor/worktrees"}, []string{"/.sculptor/"}},
	{"Zed", []string{"Library/Application Support/Zed/worktrees"}, []string{"/Zed/worktrees/"}},
	{"VS Code Copilot", []string{"Library/Application Support/Code/User/worktrees"}, []string{"/Code/User/worktrees/", ".copilot/worktrees/"}},
	{".worktrees dir", nil, []string{"/.worktrees/", "/worktrees/"}},
}

var defaultProjectDirs = []string{
	"Github", "GitHub", "github", "Code", "code", "Projects", "projects", "dev", "Dev",
	"Developer", "src", "repos", "Repos", "workspace", "Workspace", "work", "git", "Sites",
}

func expandPath(p string) string {
	p = os.Expand(p, func(v string) string {
		switch v {
		case "TMPDIR":
			return strings.TrimRight(os.TempDir(), "/")
		case "USER":
			if u := os.Getenv("USER"); u != "" {
				return u
			}
			return filepath.Base(homeDir)
		case "HOME":
			return homeDir
		}
		if val, ok := os.LookupEnv(v); ok && val != "" {
			return val
		}
		return "\x00unset-" + v // unknown/empty var: make the path match nothing
	})
	if strings.Contains(p, "\x00") {
		return "/nonexistent/" + filepath.Base(p)
	}
	if p == "~" {
		return homeDir
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(homeDir, p[2:])
	}
	if !filepath.IsAbs(p) {
		return filepath.Join(homeDir, p)
	}
	return filepath.Clean(p)
}

func classifyWorktree(path string) (app string, manual bool) {
	for _, a := range aiApps {
		for _, m := range a.marks {
			if strings.Contains(path, m) {
				return a.name, a.name == ".worktrees dir"
			}
		}
	}
	return "Manual / other", true
}

// skipDescend: never walk into these (unless a rule matched them first).
var skipDescend = map[string]bool{
	".git": true, "node_modules": true, ".Trash": true, ".Spotlight-V100": true,
	".fseventsd": true, ".DocumentRevisions-V100": true,
}

type Scanner struct {
	opt     *Options
	plugins []*Plugin
	m       *matcher

	mu         sync.Mutex
	items      []*Item
	byPath     map[string]*Item
	commons    map[string]bool   // git common dirs already enumerated
	registered map[string]string // worktree path → admin dir (from <common>/worktrees)
	visited    sync.Map

	Dirs atomic.Int64
}

func NewScanner(opt *Options, plugins []*Plugin) *Scanner {
	return &Scanner{
		opt: opt, plugins: plugins, m: newMatcher(plugins),
		byPath: map[string]*Item{}, commons: map[string]bool{}, registered: map[string]string{},
	}
}

func (s *Scanner) add(it *Item) *Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.byPath[it.Path]; ok {
		return old
	}
	it.ID = len(s.items)
	if it.Size == 0 && !it.Stale {
		it.Size = -1
	}
	s.items = append(s.items, it)
	s.byPath[it.Path] = it
	return it
}

func (s *Scanner) roots() []string {
	var roots []string
	seen := map[string]bool{}
	push := func(p string) {
		p = canonical(expandPath(p))
		if seen[p] {
			return
		}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			seen[p] = true
			roots = append(roots, p)
		}
	}
	if !s.opt.NoWorktrees && len(s.opt.ScanRoots) == 0 {
		for _, a := range aiApps {
			for _, r := range a.roots {
				push(r)
			}
		}
	}
	if len(s.opt.ScanRoots) > 0 {
		for _, r := range s.opt.ScanRoots {
			push(r)
		}
	} else {
		for _, d := range defaultProjectDirs {
			push(d)
		}
	}
	return roots
}

// Scan discovers everything. It only reads directory metadata and tiny git
// files; sizes and git status are computed afterwards by Enrich.
func (s *Scanner) Scan() []*Item {
	var wg sync.WaitGroup
	if s.opt.NoWorktrees && s.opt.NoArtifacts {
		s.scanCaches() // nothing to find on disk walks
		return s.items
	}
	for _, r := range s.roots() {
		root := &frame{path: r, name: filepath.Base(r)}
		spawnOrInline(scanSlots, &wg, func() { s.walk(root, 0, nil) })
	}
	wg.Wait()

	if !s.opt.NoWorktrees {
		// Worktrees registered with a repo but living outside the scanned
		// roots get walked too; registrations whose dir is gone are stale.
		for round := 0; round < 3; round++ {
			s.mu.Lock()
			var extra []string
			for p, admin := range s.registered {
				if _, ok := s.byPath[p]; ok {
					continue
				}
				if _, err := os.Lstat(p); err == nil {
					extra = append(extra, p)
				} else {
					s.mu.Unlock()
					s.addStale(p, admin)
					s.mu.Lock()
				}
			}
			s.mu.Unlock()
			if len(extra) == 0 {
				break
			}
			for _, p := range extra {
				f := &frame{path: p, name: filepath.Base(p)}
				spawnOrInline(scanSlots, &wg, func() { s.walk(f, 0, nil) })
			}
			wg.Wait()
		}
	}
	if !s.opt.NoCaches {
		s.scanCaches()
	}
	s.linkParents()
	return s.items
}

func (s *Scanner) walk(f *frame, depth int, owner *Item) {
	if _, dup := s.visited.LoadOrStore(f.path, struct{}{}); dup {
		return
	}
	fd, err := openDir(f.path)
	if err != nil {
		return
	}
	ents, _ := readDirBulk(fd, make([]dirent, 0, 32))
	unix.Close(fd)
	s.Dirs.Add(1)

	f.names = make(map[string]struct{}, len(ents))
	f.list = make([]string, len(ents))
	for i := range ents {
		f.names[ents[i].name] = struct{}{}
		f.list[i] = ents[i].name
		if ents[i].name == ".git" && !s.opt.NoWorktrees {
			switch ents[i].typ {
			case vDIR:
				s.noteCommon(canonical(f.path + "/.git"))
			case vREG:
				if wt := s.addWorktreeDir(f.path, owner); wt != nil {
					owner = wt
				}
			}
		}
	}
	var wg sync.WaitGroup
	for i := range ents {
		e := &ents[i]
		if e.typ != vDIR || e.name == ".git" {
			continue
		}
		sub := f.path + "/" + e.name
		if strings.HasPrefix(e.name, trashPrefix) {
			s.add(&Item{Kind: KindTrash, Group: "Leftovers", Path: sub, Project: tildify(f.path),
				Label: e.name, Note: "left behind by an interrupted claude-cleaner run"})
			continue
		}
		if !s.opt.NoArtifacts {
			if r := s.m.match(f, e.name); r != nil {
				s.addArtifact(sub, r, owner)
				continue
			}
		}
		if depth >= s.opt.MaxDepth || skipDescend[e.name] || (e.name == "Library" && f.path == homeDir) {
			continue
		}
		child := &frame{path: sub, name: e.name, parent: f}
		spawnOrInline(scanSlots, &wg, func() { s.walk(child, depth+1, owner) })
	}
	wg.Wait()
	f.names, f.list = nil, nil
}

func readSmall(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(bytes.TrimSpace(b))
}

func (s *Scanner) noteCommon(common string) {
	s.mu.Lock()
	if s.commons[common] {
		s.mu.Unlock()
		return
	}
	s.commons[common] = true
	s.mu.Unlock()
	ents, err := os.ReadDir(common + "/worktrees")
	if err != nil {
		return
	}
	for _, e := range ents {
		admin := common + "/worktrees/" + e.Name()
		g := readSmall(admin + "/gitdir")
		if g == "" {
			continue
		}
		if !filepath.IsAbs(g) {
			g = filepath.Join(admin, g)
		}
		wt := canonical(filepath.Dir(filepath.Clean(g)))
		s.mu.Lock()
		s.registered[wt] = admin
		s.mu.Unlock()
	}
}

func (s *Scanner) addWorktreeDir(path string, owner *Item) *Item {
	g := readSmall(path + "/.git")
	if !strings.HasPrefix(g, "gitdir:") {
		return nil
	}
	admin := strings.TrimSpace(strings.TrimPrefix(g, "gitdir:"))
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(path, admin)
	}
	admin = canonical(admin)
	if !strings.Contains(admin, "/worktrees/") {
		return nil // submodule checkout, not a worktree
	}
	app, manual := classifyWorktree(path)
	it := &Item{
		Kind: KindWorktree, Group: app, Path: path, Admin: admin, Manual: manual,
		Changes: -1, Unreachable: -1, Ignored: -1, Parent: owner,
	}
	if fi, err := os.Stat(admin); err != nil || !fi.IsDir() {
		it.Orphan = true
		it.Admin = ""
		it.Project = tildify(strings.SplitN(admin, "/.git/", 2)[0])
		it.Label = filepath.Base(path)
		it.ModTime = mtime(path)
		it.Changes, it.Unreachable = 0, 0
		it.GitErr = "git metadata missing (" + tildify(admin) + ")"
		return s.add(it)
	}
	if back := readSmall(admin + "/gitdir"); back != "" && canonical(filepath.Dir(back)) != path {
		// admin dir belongs to a different checkout; this is a stray copy
		it.Orphan = true
		it.Admin = ""
		it.Changes, it.Unreachable = 0, 0
		it.GitErr = "git metadata points to " + tildify(filepath.Dir(back))
	}
	common := readSmall(admin + "/commondir")
	if common == "" {
		common = "../.."
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(admin, common)
	}
	common = canonical(common)
	s.noteCommon(common)
	it.Project = tildify(strings.TrimSuffix(common, "/.git"))
	head := readSmall(admin + "/HEAD")
	if b, ok := strings.CutPrefix(head, "ref: refs/heads/"); ok {
		it.Branch = b
		it.Label = b
	} else {
		it.Detached = true
		if len(head) >= 8 {
			it.Label = "detached @ " + head[:8]
		}
	}
	_, err := os.Stat(admin + "/locked")
	it.Locked = err == nil
	it.ModTime = maxTime(mtime(admin+"/index"), mtime(admin+"/logs/HEAD"), mtime(admin+"/HEAD"), mtime(path))
	return s.add(it)
}

func (s *Scanner) addStale(path, admin string) {
	app, manual := classifyWorktree(path)
	common := filepath.Dir(filepath.Dir(admin))
	it := &Item{
		Kind: KindWorktree, Group: app, Path: path, Admin: admin, Stale: true, Manual: manual,
		Project: tildify(strings.TrimSuffix(common, "/.git")), Label: filepath.Base(path),
		Changes: 0, Unreachable: 0, Ignored: -1, ModTime: mtime(admin),
		Note: "directory already gone; removes the leftover git registration",
	}
	if head := readSmall(admin + "/HEAD"); strings.HasPrefix(head, "ref: refs/heads/") {
		it.Branch = strings.TrimPrefix(head, "ref: refs/heads/")
		it.Label = it.Branch
	}
	s.add(it)
}

func (s *Scanner) addArtifact(path string, r *Rule, owner *Item) {
	top := path
	for range r.parts {
		top = filepath.Dir(top)
	}
	s.add(&Item{
		Kind: KindArtifact, Group: r.plugin.Name, Path: path, Project: tildify(top),
		Label: r.Path, Risk: r.Risk, Note: r.Note, Restore: r.Restore, Rule: r,
		ModTime: mtime(path), Parent: owner, Ignored: -1, Changes: 0, Unreachable: 0,
	})
}

func (s *Scanner) scanCaches() {
	trashSeen := map[string]bool{}
	defer func() {
		// interrupted deletions of caches leave trash beside the cache dir
		for dir := range trashSeen {
			left, _ := filepath.Glob(filepath.Join(dir, trashPrefix+"*"))
			for _, t := range left {
				if fi, err := os.Lstat(t); err == nil && fi.IsDir() {
					s.add(&Item{Kind: KindTrash, Group: "Leftovers", Path: t, Project: tildify(dir),
						Label: filepath.Base(t), Note: "left behind by an interrupted claude-cleaner run"})
				}
			}
		}
	}()
	for _, p := range s.plugins {
		for i := range p.Caches {
			c := &p.Caches[i]
			pat := expandPath(c.Path)
			trashSeen[filepath.Dir(pat)] = true
			matches, _ := filepath.Glob(pat)
			for _, m := range matches {
				m = canonical(m)
				fi, err := os.Lstat(m)
				if err != nil || !fi.IsDir() {
					continue
				}
				it := &Item{
					Kind: KindCache, Group: p.Name, Path: m, Project: tildify(filepath.Dir(m)),
					Label: tildify(m), Risk: c.Risk, Note: c.Note, CacheRule: c,
					ModTime: fi.ModTime(), Ignored: -1,
				}
				if !c.SafeRm {
					bin := strings.Fields(c.Clean)
					switch {
					case len(bin) == 0:
						it.Blocked = "not safe to delete directly"
					case lookPath(bin[0]) == "":
						it.Blocked = "needs `" + bin[0] + "` to clean safely (" + c.Clean + ")"
					default:
						it.Restore = "runs: " + c.Clean
					}
				} else if c.Clean != "" {
					it.Restore = "official: " + c.Clean
				}
				s.add(it)
			}
		}
	}
}

// linkParents points every item at its nearest enclosing item, so totals
// and deletions never double count.
func (s *Scanner) linkParents() {
	for _, it := range s.items {
		if it.Kind == KindCache || it.Kind == KindTrash {
			continue
		}
		for d := filepath.Dir(it.Path); d != "/" && d != "."; d = filepath.Dir(d) {
			if p, ok := s.byPath[d]; ok && p.Kind == KindWorktree {
				it.Parent = p
				break
			}
		}
	}
}

func lookPath(bin string) string {
	p, err := exec.LookPath(bin)
	if err != nil {
		return ""
	}
	return p
}

func mtime(p string) time.Time {
	var st unix.Stat_t
	if unix.Lstat(p, &st) != nil {
		return time.Time{}
	}
	return time.Unix(st.Mtim.Sec, st.Mtim.Nsec)
}

func maxTime(ts ...time.Time) time.Time {
	var m time.Time
	for _, t := range ts {
		if t.After(m) {
			m = t
		}
	}
	return m
}

// ---------------- enrichment (runs after the list is on screen) ----------------

// post applies a mutation on the owner goroutine (TUI update loop or list mode).
type poster func(func())

// Enrich runs the safety checks (process cwds, git status, tracked/ignored)
// and sizing concurrently. safe fires once the safety checks are in, so
// deletion can proceed while large caches are still being measured.
func (s *Scanner) Enrich(items []*Item, post poster, safe, done func()) {
	var wg, safety sync.WaitGroup
	wg.Add(4)
	safety.Add(3)
	timed := func(name string, f func()) {
		defer wg.Done()
		t := time.Now()
		f()
		if os.Getenv("CLEANER_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "enrich %-10s %s\n", name, time.Since(t).Round(time.Millisecond))
		}
	}
	go timed("procs", func() { defer safety.Done(); s.inUse(items, post) })
	go timed("status", func() { defer safety.Done(); s.gitStatus(items, post) })
	go timed("ignore", func() { defer safety.Done(); s.gitIgnoreCheck(items, post) })
	go timed("sizes", func() { s.sizes(items, post) })
	go func() { safety.Wait(); safe() }()
	go func() { wg.Wait(); done() }()
}

// inUse marks items that contain the cwd of a running process (agent
// sessions, dev servers, shells). One lsof call covers every process.
func (s *Scanner) inUse(items []*Item, post poster) {
	cwds := processCwds()
	if self, err := os.Getwd(); err == nil {
		cwds = append(cwds, procCwd{canonical(self), "this shell"})
	}
	for _, it := range items {
		if it.Kind == KindTrash || it.Stale {
			continue
		}
		pre := it.Path + "/"
		for _, c := range cwds {
			if c.path == it.Path || strings.HasPrefix(c.path, pre) {
				who := c.who
				post(func() { it.InUse = who })
				break
			}
		}
	}
}

func gitCmd(dir string, args ...string) *exec.Cmd {
	c := exec.Command("git", append([]string{"--no-optional-locks", "-C", dir}, args...)...)
	c.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return c
}

func (s *Scanner) gitStatus(items []*Item, post poster) {
	sem := make(chan struct{}, runtime.NumCPU())
	var wg sync.WaitGroup
	for _, it := range items {
		if it.Kind != KindWorktree || it.Stale || it.Orphan {
			continue
		}
		if s.opt.NoGit {
			post(func() { it.Changes, it.Unreachable = 0, 0; it.GitErr = "git checks skipped" })
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			changes, unreach := -1, 0
			var gerr string
			out, err := gitCmd(it.Path, "status", "--porcelain=v1", "-z",
				"--untracked-files=normal", "--ignore-submodules=all", "--no-renames").Output()
			if err != nil {
				gerr = "git status failed: " + firstLine(err)
			} else {
				changes = bytes.Count(out, []byte{0})
			}
			if it.Detached && err == nil {
				out, err := gitCmd(it.Path, "rev-list", "--count", "HEAD", "--not",
					"--branches", "--remotes", "--tags").Output()
				if err == nil {
					unreach = atoiTrim(out)
				}
			}
			post(func() {
				it.Changes, it.Unreachable, it.GitErr = changes, unreach, gerr
				if changes < 0 {
					it.Changes = 1 // unknown state counts as dirty: never auto-select
				}
			})
		}()
	}
	wg.Wait()
}

func firstLine(err error) string {
	if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
		return strings.SplitN(strings.TrimSpace(string(ee.Stderr)), "\n", 2)[0]
	}
	return err.Error()
}

func atoiTrim(b []byte) int {
	n := 0
	for _, c := range bytes.TrimSpace(b) {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// gitIgnoreCheck asks each repo (2 git calls per repo, batched) whether its
// artifact candidates hold tracked files or are not gitignored.
func (s *Scanner) gitIgnoreCheck(items []*Item, post poster) {
	byRepo := map[string][]*Item{}
	for _, it := range items {
		if it.Kind != KindArtifact {
			continue
		}
		repo := findRepoRoot(it.Path)
		if repo == "" {
			continue
		}
		byRepo[repo] = append(byRepo[repo], it)
	}
	if s.opt.NoGit {
		return
	}
	sem := make(chan struct{}, runtime.NumCPU())
	var wg sync.WaitGroup
	for repo, its := range byRepo {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			rel := make(map[string]*Item, len(its))
			for _, it := range its {
				rel[strings.TrimPrefix(it.Path, repo+"/")] = it
			}
			tracked := map[*Item]bool{}
			rels := make([]string, 0, len(rel))
			for r := range rel {
				rels = append(rels, r)
			}
			failed := ""
			for i := 0; i < len(rels); i += 400 {
				chunk := rels[i:min(i+400, len(rels))]
				c := gitCmd(repo, append([]string{"ls-files", "-z", "--"}, chunk...)...)
				c.Env = append(c.Env, "GIT_LITERAL_PATHSPECS=1")
				out, err := c.Output()
				if err != nil {
					failed = firstLine(err)
					break
				}
				for _, f := range bytes.Split(out, []byte{0}) {
					for p := string(f); p != "." && p != ""; p = filepath.Dir(p) {
						if it, ok := rel[p]; ok {
							tracked[it] = true
							break
						}
					}
				}
			}
			if failed != "" {
				// fail closed: if we can't prove nothing is tracked, don't allow it
				for _, it := range its {
					post(func() { it.Blocked = "git check failed: " + failed })
				}
				return
			}
			var in2 bytes.Buffer
			for r := range rel {
				in2.WriteString(r + "/")
				in2.WriteByte(0)
			}
			c := gitCmd(repo, "check-ignore", "-z", "--stdin")
			c.Stdin = &in2
			out, _ := c.Output() // exit 1 = nothing ignored
			ignored := map[string]bool{}
			for _, f := range bytes.Split(out, []byte{0}) {
				ignored[strings.TrimSuffix(string(f), "/")] = true
			}
			for r, it := range rel {
				tr, ig := tracked[it], ignored[r]
				post(func() {
					it.Tracked = tr
					it.Ignored = 0
					if ig {
						it.Ignored = 1
					}
					switch {
					case tr:
						it.Blocked = "contains git-tracked files"
					case !ig && it.Risk == RiskHigh:
						it.Blocked = "high-risk name and not gitignored"
					}
				})
			}
		}()
	}
	wg.Wait()
}

func findRepoRoot(p string) string {
	for d := filepath.Dir(p); d != "/" && d != "." && d != homeDir; d = filepath.Dir(d) {
		if _, err := os.Lstat(d + "/.git"); err == nil {
			return d
		}
	}
	return ""
}

// sizes measures every item in parallel. A worktree's walk skips its child
// items, which are measured once and added in, so no tree is walked twice.
func (s *Scanner) sizes(items []*Item, post poster) {
	children := map[*Item][]*Item{}
	for _, it := range items {
		if it.Parent != nil {
			children[it.Parent] = append(children[it.Parent], it)
		}
	}
	type fut struct {
		done  chan struct{}
		bytes int64
		files int64
	}
	futs := make(map[*Item]*fut, len(items))
	for _, it := range items {
		futs[it] = &fut{done: make(chan struct{})}
	}
	// leaves first (worktrees wait on their artifacts), huge global caches last
	rank := func(it *Item) int {
		switch {
		case it.Kind == KindCache:
			return 2
		case len(children[it]) > 0:
			return 1
		}
		return 0
	}
	order := append([]*Item(nil), items...)
	sort.SliceStable(order, func(i, j int) bool { return rank(order[i]) < rank(order[j]) })
	sem := make(chan struct{}, runtime.NumCPU())
	var wg sync.WaitGroup
	for _, it := range order {
		f := futs[it]
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !it.Stale {
				sem <- struct{}{}
				excl := map[string]bool{}
				for _, c := range children[it] {
					excl[c.Path] = true
				}
				r := dirSizeExcl(it.Path, excl)
				<-sem
				f.bytes, f.files = r.bytes, r.files
			}
			for _, c := range children[it] {
				cf := futs[c]
				<-cf.done
				f.bytes += cf.bytes
				f.files += cf.files
			}
			b, n := f.bytes, f.files
			close(f.done)
			post(func() { it.Size, it.Files = b, n })
		}()
	}
	wg.Wait()
}
