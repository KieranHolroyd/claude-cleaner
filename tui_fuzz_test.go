package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// fakeItems builds a varied item set under a path that doesn't exist, so
// nothing a test does can reach real files.
func fakeItems(r *rand.Rand, n int) []*Item {
	names := []string{"node_modules", "target", "日本語プロジェクト", "🚀rocket", "a", "", "very-long-" + strings.Repeat("x", 120)}
	groups := []string{"Claude Code", "Node.js", "Rust", "Python", "Leftovers", "Codex"}
	var items []*Item
	for i := 0; i < n; i++ {
		k := Kind(r.Intn(4))
		name := names[r.Intn(len(names))]
		it := &Item{
			ID: i, Kind: k, Group: groups[r.Intn(len(groups))],
			Path:    fmt.Sprintf("/nonexistent-cc-fuzz/%d/%s", i, name),
			Project: "~/proj/" + name, Label: name, Risk: Risk(r.Intn(3)),
			Size: int64(r.Intn(5)-1) * int64(r.Intn(1<<30)), ModTime: time.Now().Add(-time.Duration(r.Intn(1000)) * time.Hour),
			Changes: r.Intn(3) - 1, Unreachable: r.Intn(2), Ignored: r.Intn(3) - 1,
			Stale: r.Intn(5) == 0, Orphan: r.Intn(7) == 0, Locked: r.Intn(9) == 0,
		}
		if r.Intn(6) == 0 {
			it.Blocked = "contains git-tracked files"
		}
		if r.Intn(8) == 0 {
			it.InUse = "node (pid 1)"
		}
		if len(items) > 0 && r.Intn(4) == 0 {
			it.Parent = items[r.Intn(len(items))]
		}
		items = append(items, it)
	}
	return items
}

var fuzzKeys = []tea.KeyMsg{
	{Type: tea.KeyUp}, {Type: tea.KeyDown}, {Type: tea.KeyPgUp}, {Type: tea.KeyPgDown},
	{Type: tea.KeyHome}, {Type: tea.KeyEnd}, {Type: tea.KeyTab}, {Type: tea.KeyShiftTab},
	{Type: tea.KeySpace, Runes: []rune{' '}}, {Type: tea.KeyEnter}, {Type: tea.KeyLeft}, {Type: tea.KeyRight},
	{Type: tea.KeyEsc}, {Type: tea.KeyBackspace}, {Type: tea.KeyCtrlU}, {Type: tea.KeyCtrlD},
}

func runeKey(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

func TestTUIFuzz(t *testing.T) {
	runes := []string{"j", "k", "g", "G", "x", "a", "n", "i", "s", "S", "e", "o", "/", "h", "l",
		"d", "y", "n", "D", "E", "L", "T", "日", "🚀", "jjkk", "ad", "yy", "DELETE", "r"}
	sizes := [][2]int{{1, 1}, {2, 2}, {10, 3}, {40, 8}, {80, 24}, {200, 60}, {5, 100}}
	iters := 400
	if testing.Short() {
		iters = 50
	}
	for seed := 0; seed < iters; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		var trail []string
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("seed %d panic: %v\nlast keys: %s", seed, p, strings.Join(tail(trail, 25), " "))
				}
			}()
			opt := &Options{MaxDepth: 1, WorktreeIdle: time.Hour, ArtifactIdle: time.Hour, NoGit: true, Disabled: map[string]bool{}}
			m := newModel(opt, nil, true)
			if !m.dry {
				t.Fatal("fuzz must run in dry mode")
			}
			m.scanner = NewScanner(opt, nil)
			m.gen = 1
			sz := sizes[r.Intn(len(sizes))]
			m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
			n := []int{0, 1, 2, 5, 40, 300}[r.Intn(6)]
			m.Update(scanDoneMsg{gen: m.gen, items: fakeItems(r, n)})
			for step := 0; step < 300; step++ {
				var msg tea.Msg
				switch x := r.Intn(20); {
				case x < 10:
					k := fuzzKeys[r.Intn(len(fuzzKeys))]
					msg, trail = k, append(trail, k.String())
				case x < 17:
					k := runeKey(runes[r.Intn(len(runes))])
					if r.Intn(10) == 0 {
						k.Paste = true
					}
					msg, trail = k, append(trail, "'"+k.String()+"'")
				case x == 17:
					msg, trail = tickMsg{}, append(trail, "tick")
				case x == 18:
					msg, trail = safeDoneMsg{gen: m.gen - r.Intn(2)}, append(trail, "safe")
				default:
					sz := sizes[r.Intn(len(sizes))]
					msg, trail = tea.WindowSizeMsg{Width: sz[0], Height: sz[1]}, append(trail, fmt.Sprintf("size%v", sz))
				}
				m.Update(msg)
				switch m.scr {
				case scrScanning: // a rescan was requested: deliver fake results
					m.Update(scanDoneMsg{gen: m.gen, items: fakeItems(r, r.Intn(60))})
				case scrDeleting: // run the (dry) deletion synchronously
					done := make(chan struct{})
					m.run.Run(m.post, func() { close(done) })
					<-done
					m.Update(deleteDoneMsg{})
				}
				_ = m.View()
				if len(m.rows) == 0 && m.cursor != 0 || len(m.rows) > 0 && (m.cursor < 0 || m.cursor >= len(m.rows)) {
					t.Fatalf("seed %d: cursor %d out of range (rows %d)\nlast keys: %s", seed, m.cursor, len(m.rows), strings.Join(tail(trail, 25), " "))
				}
				if m.offset < 0 {
					t.Fatalf("seed %d: negative offset %d", seed, m.offset)
				}
			}
		}()
	}
}

func tail(s []string, n int) []string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func TestTrimLeftWide(t *testing.T) {
	for _, s := range []string{"", "a", "日本語プロジェクト/日本語", "🚀🚀🚀🚀🚀🚀🚀🚀", strings.Repeat("é", 50)} {
		for w := -3; w < 30; w++ {
			got := trimLeft(s, w)
			if sw, lim := ansi.StringWidth(got), max(w, 4); ansi.StringWidth(s) > lim && sw > lim {
				t.Errorf("trimLeft(%q,%d) = %q width %d", s, w, got, sw)
			}
		}
	}
	if dropLastRune("日本") != "日" || dropLastRune("") != "" {
		t.Error("dropLastRune")
	}
}
