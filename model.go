package main

import (
	"strings"
	"time"
)

type Kind int

const (
	KindWorktree Kind = iota
	KindArtifact
	KindCache
	KindTrash
)

func (k Kind) Section() string {
	return [...]string{"Worktrees", "Dependencies & build output", "Global caches", "Interrupted deletions"}[k]
}

type Item struct {
	ID      int
	Kind    Kind
	Group   string // AI app or ecosystem name
	Path    string // what gets deleted (may not exist for stale worktrees)
	Project string // repo / project dir for display
	Label   string // branch, rule path, cache path
	Risk    Risk
	Note    string
	Restore string
	ModTime time.Time

	Size      int64 // -1 = still measuring
	Files     int64
	Parent    *Item // nearest enclosing item (artifact inside a worktree)
	Rule      *Rule
	CacheRule *CacheRule

	// worktree state
	Admin       string // <common>/worktrees/<name>, removed with the worktree
	Branch      string
	Detached    bool
	Locked      bool
	Stale       bool // registered with git, directory gone
	Orphan      bool // directory exists, git metadata gone
	Manual      bool // not created by a known AI app
	Changes     int  // -1 = unknown; uncommitted + untracked entries
	Unreachable int  // -1 = unknown; commits on detached HEAD not on any ref
	GitErr      string

	// artifact state
	repo    string
	Tracked bool // contains git-tracked files → never deletable
	Ignored int  // 1 ignored, 0 not ignored, -1 unknown / not in a repo

	InUse   string // process with cwd inside, e.g. "node (pid 123)"
	Blocked string // non-empty → cannot be selected

	Selected bool
	Touched  bool // user toggled; stop auto-selecting
	Deleted  bool
	DelErr   string
}

func (it *Item) pending() bool {
	if it.Size < 0 {
		return true
	}
	return it.Kind == KindWorktree && !it.Stale && !it.Orphan && it.Changes < 0
}

func (it *Item) Selectable() bool { return it.Blocked == "" && !it.Deleted }

// covered reports whether an ancestor item is selected (so this one goes
// with it and must not be counted or deleted twice).
func (it *Item) covered() bool {
	for p := it.Parent; p != nil; p = p.Parent {
		if p.Selected {
			return true
		}
	}
	return false
}

// Warnings that need to be shown before deleting.
func (it *Item) Warnings() []string {
	var w []string
	if it.Changes > 0 {
		w = append(w, plural(it.Changes, "uncommitted change"))
	}
	if it.Unreachable > 0 {
		w = append(w, plural(it.Unreachable, "commit")+" only reachable from this worktree")
	}
	if it.InUse != "" {
		w = append(w, "in use by "+it.InUse)
	}
	if it.Locked {
		w = append(w, "locked")
	}
	if it.Orphan {
		w = append(w, "orphaned: git metadata gone, changes can't be checked")
	}
	if it.Kind == KindWorktree && it.Manual {
		w = append(w, "not created by an AI app")
	}
	if it.Kind == KindArtifact && it.Ignored == 0 {
		w = append(w, "not gitignored")
	}
	if it.Risk == RiskHigh {
		w = append(w, "high risk rule")
	}
	return w
}

// suggest is the default selection: things that are clearly safe and idle.
func (it *Item) suggest(o *Options) bool {
	if !it.Selectable() || it.InUse != "" {
		return false
	}
	age := time.Since(it.ModTime)
	switch it.Kind {
	case KindTrash:
		return true
	case KindWorktree:
		if it.Stale {
			return true
		}
		if it.Manual || it.Orphan || it.Locked {
			return false
		}
		return it.Changes == 0 && it.Unreachable == 0 && age >= o.WorktreeIdle
	case KindArtifact:
		return it.Rule != nil && it.Rule.Default && it.Risk == RiskLow &&
			it.Ignored != 0 && age >= o.ArtifactIdle
	}
	return false
}

func plural(n int, s string) string {
	if n == 1 {
		return "1 " + s
	}
	return itoa(n) + " " + s + "s"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func tildify(p string) string {
	if homeDir != "" && strings.HasPrefix(p, homeDir+"/") {
		return "~" + p[len(homeDir):]
	}
	return p
}
