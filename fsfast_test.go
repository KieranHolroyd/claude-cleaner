package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// The bulk parser must agree with plain readdir+lstat, across multiple
// getattrlistbulk calls (more entries than one 256 KiB buffer holds).
func TestReadDirBulkMatchesPortable(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 6000; i++ {
		name := fmt.Sprintf("%05d-%s", i, strings.Repeat("n", 150))
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"日本語", "🚀 space", "é", ".hidden", "a\tb"} {
		os.Mkdir(filepath.Join(dir, n), 0o755)
	}
	os.Symlink("/nonexistent", filepath.Join(dir, "link"))
	fd, err := openDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	bulk, err := readDirAttr(fd, nil)
	if err != nil {
		t.Fatal(err)
	}
	port, err := readDirPortable(fd, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := func(ds []dirent) []string {
		var out []string
		for _, d := range ds {
			out = append(out, fmt.Sprintf("%s|%d", d.name, d.typ))
		}
		sort.Strings(out)
		return out
	}
	a, b := key(bulk), key(port)
	if len(a) != 6006 || len(a) != len(b) {
		t.Fatalf("bulk %d entries, portable %d (want 6006)", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("mismatch at %d: %q vs %q", i, a[i], b[i])
		}
	}
}

func TestRemoveTreeAwkward(t *testing.T) {
	root := filepath.Join(t.TempDir(), "victim")
	deep := root
	for i := 0; i < 60; i++ {
		deep = filepath.Join(deep, "d")
	}
	os.MkdirAll(deep, 0o755)
	os.WriteFile(filepath.Join(deep, "f"), nil, 0o444)
	ro := filepath.Join(root, "ro")
	os.MkdirAll(filepath.Join(ro, "sub"), 0o755)
	os.WriteFile(filepath.Join(ro, "sub", "f"), nil, 0o444)
	os.Chmod(filepath.Join(ro, "sub"), 0o555)
	os.Chmod(ro, 0o555)
	os.Mkdir(filepath.Join(root, "日本語"), 0o755)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o644)
	os.Symlink(outside, filepath.Join(root, "link-out")) // must not be followed
	var p progress
	if err := removeTree(root, &p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatal("root still exists")
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatal("followed a symlink out of the tree!")
	}
}
