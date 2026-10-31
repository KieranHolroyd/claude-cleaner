package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// plan returns the items that will actually be deleted: selected,
// selectable, and not already covered by a selected ancestor.
func plan(items []*Item) []*Item {
	var out []*Item
	for _, it := range items {
		if it.Selected && it.Selectable() && !it.covered() {
			out = append(out, it)
		}
	}
	// drop anything nested under another planned path (belt and braces)
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	kept := out[:0]
	for _, it := range out {
		if n := len(kept); n > 0 && strings.HasPrefix(it.Path, kept[n-1].Path+"/") {
			continue
		}
		kept = append(kept, it)
	}
	return kept
}

func planBytes(items []*Item) int64 {
	var b int64
	for _, it := range items {
		if it.Size > 0 {
			b += it.Size
		}
	}
	return b
}

var protected = map[string]bool{}

func initProtected() {
	for _, p := range []string{"", "Library", "Documents", "Desktop", "Downloads", "Pictures", "Movies",
		"Music", "Applications", "Library/Caches", "Library/Application Support", ".config", ".local",
		".local/share", ".cache", "Github", "GitHub", "Code", "Projects", "Developer", ".ssh", ".gnupg"} {
		protected[filepath.Join(homeDir, p)] = true
	}
	for _, p := range []string{"/", "/Users", "/System", "/Applications", "/Library", "/private", "/tmp",
		"/private/tmp", "/var", "/usr", "/opt", "/opt/homebrew", "/Volumes"} {
		protected[p] = true
	}
}

func safePath(p string) error {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return fmt.Errorf("refusing non-canonical path %q", p)
	}
	if protected[p] || strings.Count(p, "/") < 3 {
		return fmt.Errorf("refusing protected path %q", p)
	}
	return nil
}

func randSuffix() string {
	var b [6]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// removeAdmin drops a worktree's registration (what `git worktree prune`
// does) after checking it really belongs to that worktree.
func removeAdmin(admin, wtPath string) error {
	if admin == "" {
		return nil
	}
	if !strings.Contains(admin, "/worktrees/") || filepath.Base(filepath.Dir(admin)) != "worktrees" {
		return fmt.Errorf("unexpected git admin dir %q", admin)
	}
	if back := readSmall(admin + "/gitdir"); back != "" && canonical(filepath.Dir(back)) != wtPath {
		return fmt.Errorf("git admin dir %s now belongs to %s", admin, filepath.Dir(back))
	}
	return os.RemoveAll(admin)
}

type DeleteRun struct {
	Items   []*Item
	Total   int64
	Prog    progress
	Start   time.Time
	Dry     bool
	mu      sync.Mutex
	Done    int
	Failed  int
	Log     []string
	Elapsed time.Duration // guarded by mu; use elapsed()
}

func (d *DeleteRun) elapsed() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.Elapsed
}

func (d *DeleteRun) logf(format string, a ...any) {
	d.mu.Lock()
	d.Log = append(d.Log, fmt.Sprintf(format, a...))
	d.mu.Unlock()
}

func (d *DeleteRun) finish(it *Item, err error, post poster) {
	d.mu.Lock()
	d.Done++
	if err != nil {
		d.Failed++
	}
	d.mu.Unlock()
	post(func() {
		if err != nil {
			it.DelErr = err.Error()
		} else {
			it.Deleted = true
			it.Selected = false
		}
	})
}

// Run deletes everything. Phase 1 (sequential, microseconds per item):
// verify, atomically rename each target to a sibling trash name and drop
// git registrations, so apps and git stop seeing them immediately and a
// crash leaves only clearly named trash. Phase 2: parallel unlink.
func (d *DeleteRun) Run(post poster, done func()) {
	if d.Start.IsZero() {
		d.Start = time.Now()
	}
	if d.Total == 0 {
		d.Total = planBytes(d.Items)
	}
	type job struct {
		it   *Item
		path string
		cmd  string
	}
	var jobs []job
	for _, it := range d.Items {
		if d.Dry {
			d.logf("would delete %s", tildify(it.Path))
			d.Prog.bytes.Add(max(it.Size, 0))
			d.finish(it, nil, post)
			continue
		}
		if err := safePath(it.Path); err != nil {
			d.finish(it, err, post)
			continue
		}
		if it.Kind == KindCache && it.CacheRule != nil && !it.CacheRule.SafeRm {
			jobs = append(jobs, job{it: it, cmd: it.CacheRule.Clean})
			continue
		}
		if it.Kind == KindWorktree && it.Stale {
			if _, err := os.Lstat(it.Path); err == nil {
				d.finish(it, errors.New("directory reappeared; rescan"), post)
				continue
			}
			d.finish(it, removeAdmin(it.Admin, it.Path), post)
			continue
		}
		if _, err := os.Lstat(it.Path); os.IsNotExist(err) {
			if it.Kind == KindWorktree {
				removeAdmin(it.Admin, it.Path)
			}
			d.finish(it, nil, post)
			continue
		}
		if it.Kind == KindWorktree && !it.Orphan {
			g := strings.TrimSpace(strings.TrimPrefix(readSmall(it.Path+"/.git"), "gitdir:"))
			if !filepath.IsAbs(g) {
				g = filepath.Join(it.Path, g)
			}
			if canonical(g) != it.Admin {
				d.finish(it, fmt.Errorf("worktree changed since scan (.git → %s); rescan", g), post)
				continue
			}
		}
		target := it.Path
		if it.Kind != KindTrash {
			base := filepath.Base(it.Path)
			if len(base) > 180 { // keep prefix+name+suffix under the 255-byte name limit
				base = strings.ToValidUTF8(base[:180], "")
			}
			trash := filepath.Join(filepath.Dir(it.Path), trashPrefix+base+"-"+randSuffix())
			if err := os.Rename(it.Path, trash); err == nil {
				target = trash
			} else {
				d.logf("rename failed for %s (%v); deleting in place", tildify(it.Path), err)
			}
		}
		if it.Kind == KindWorktree {
			if err := removeAdmin(it.Admin, it.Path); err != nil {
				d.logf("%s: %v", tildify(it.Path), err)
			}
		}
		jobs = append(jobs, job{it: it, path: target})
	}

	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if j.cmd != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				out, err := exec.CommandContext(ctx, "/bin/sh", "-c", j.cmd).CombinedOutput()
				if err != nil {
					err = fmt.Errorf("%s: %v %s", j.cmd, err, strings.TrimSpace(string(out)))
				} else {
					d.Prog.bytes.Add(max(j.it.Size, 0))
				}
				d.finish(j.it, err, post)
				return
			}
			delSlots <- struct{}{}
			err := removeTree(j.path, &d.Prog)
			<-delSlots
			d.finish(j.it, err, post)
		}()
	}
	go func() {
		wg.Wait()
		d.mu.Lock()
		d.Elapsed = time.Since(d.Start)
		d.mu.Unlock()
		done()
	}()
}
