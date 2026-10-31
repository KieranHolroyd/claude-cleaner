package main

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

// go test -run TestBench -v  (BENCH_SRC=<dir to clone>)
func TestBench(t *testing.T) {
	src := os.Getenv("BENCH_SRC")
	if src == "" {
		t.Skip("set BENCH_SRC")
	}
	base := t.TempDir()
	mk := func(name string) string {
		dst := base + "/" + name
		// cp -R (not clonefile) so the tree has real files like a worktree
		if out, err := exec.Command("cp", "-R", src, dst).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		return dst
	}
	a, b, c := mk("a"), mk("b"), mk("c")
	st := time.Now()
	s := dirSize(a)
	fmt.Printf("dirSize: %v  (%d files, %.1f MB)\n", time.Since(st), s.files, float64(s.bytes)/1e6)
	st = time.Now()
	exec.Command("du", "-sk", b).Run()
	fmt.Printf("du -sk:  %v\n", time.Since(st))
	st = time.Now()
	exec.Command("rm", "-rf", b).Run()
	fmt.Printf("rm -rf:  %v\n", time.Since(st))
	var p progress
	st = time.Now()
	if err := removeTree(a, &p); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("removeTree: %v (%d files)\n", time.Since(st), p.files.Load())
	st = time.Now()
	os.RemoveAll(c)
	fmt.Printf("os.RemoveAll: %v\n", time.Since(st))
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Fatal("not removed")
	}
}
