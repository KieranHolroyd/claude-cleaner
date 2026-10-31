package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// Concurrency budgets, tuned on APFS (M-series, 68k-file node_modules):
//
//	enumeration/size: scales to ~2x cores (read-only metadata)
//	unlink/rmdir:     peaks at ~1x cores; beyond that APFS lock contention
//	                  makes it slower (88 workers was 6x slower than 11).
//
// Directory work spawns a goroutine only when a slot is free and otherwise
// recurses inline, so trees fan out without unbounded goroutine growth.
var (
	scanSlots = make(chan struct{}, envInt("CLEANER_SCAN_JOBS", max(8, runtime.NumCPU()*2)))
	delSlots  = make(chan struct{}, envInt("CLEANER_JOBS", max(4, runtime.NumCPU())))
)

func envInt(key string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return def
}

func spawnOrInline(slots chan struct{}, wg *sync.WaitGroup, fn func()) {
	select {
	case slots <- struct{}{}:
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			fn()
		}()
	default:
		fn()
	}
}

// ---------- size ----------

type sizeResult struct {
	bytes int64
	files int64
}

func dirSize(root string) sizeResult { return dirSizeExcl(root, nil) }

// dirSizeExcl sums reclaimable bytes under root, skipping excluded subtrees.
func dirSizeExcl(root string, excl map[string]bool) sizeResult {
	var bytes, files atomic.Int64
	var walk func(path string)
	walk = func(path string) {
		fd, err := openDir(path)
		if err != nil {
			return
		}
		ents, _ := readDirBulk(fd, make([]dirent, 0, 64))
		unix.Close(fd)
		var wg sync.WaitGroup
		var b, f int64
		for i := range ents {
			e := &ents[i]
			if e.typ == vDIR {
				sub := path + "/" + e.name
				if excl[sub] {
					continue
				}
				spawnOrInline(scanSlots, &wg, func() { walk(sub) })
				continue
			}
			b += e.freed()
			f++
		}
		bytes.Add(b)
		files.Add(f)
		wg.Wait()
	}
	walk(root)
	return sizeResult{bytes.Load(), files.Load()}
}

// ---------- delete ----------

type progress struct {
	bytes atomic.Int64
	files atomic.Int64
}

type deleteErr struct {
	mu   sync.Mutex
	errs []string
}

func (d *deleteErr) add(format string, a ...any) {
	d.mu.Lock()
	if len(d.errs) < 20 {
		d.errs = append(d.errs, fmt.Sprintf(format, a...))
	}
	d.mu.Unlock()
}

// removeTree deletes root as fast as the filesystem allows: one bulk
// enumeration per directory, unlinkat(2) relative to the open dir fd,
// subdirectories fanned out in parallel, rmdir on the way back up.
func removeTree(root string, prog *progress) error {
	fi, err := os.Lstat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !fi.IsDir() {
		return os.Remove(root)
	}
	var de deleteErr
	var rm func(path string, attempt int)
	rm = func(path string, attempt int) {
		fd, err := openDir(path)
		if err == unix.EACCES || err == unix.EPERM {
			unix.Chflags(path, 0)
			unix.Chmod(path, 0o700)
			fd, err = openDir(path)
		}
		if err != nil {
			if err != unix.ENOENT {
				de.add("open %s: %v", path, err)
			}
			return
		}
		ents, err := readDirBulk(fd, make([]dirent, 0, 64))
		if err != nil {
			de.add("read %s: %v", path, err)
		}
		var wg sync.WaitGroup
		fixedPerms := false
		var b, f int64
		for i := range ents {
			e := &ents[i]
			if e.typ == vDIR {
				sub := path + "/" + e.name
				spawnOrInline(delSlots, &wg, func() { rm(sub, 0) })
				continue
			}
			err := unix.Unlinkat(fd, e.name, 0)
			if (err == unix.EACCES || err == unix.EPERM) && !fixedPerms {
				// read-only dir (e.g. Go module cache) or immutable flags
				fixedPerms = true
				unix.Fchflags(fd, 0)
				unix.Fchmod(fd, 0o700)
				err = unix.Unlinkat(fd, e.name, 0)
			}
			if err == unix.EPERM {
				unix.Chflags(path+"/"+e.name, 0)
				err = unix.Unlinkat(fd, e.name, 0)
			}
			if err != nil && err != unix.ENOENT {
				de.add("unlink %s/%s: %v", path, e.name, err)
				continue
			}
			b += e.freed()
			f++
		}
		unix.Close(fd)
		prog.bytes.Add(b)
		prog.files.Add(f)
		wg.Wait()
		err = unix.Rmdir(path)
		if err == unix.ENOTEMPTY && attempt < 3 {
			// something (Finder .DS_Store, a still-running tool) wrote mid-delete
			rm(path, attempt+1)
			return
		}
		if err == unix.EACCES || err == unix.EPERM {
			parent := filepath.Dir(path)
			unix.Chflags(parent, 0)
			unix.Chmod(parent, 0o700)
			err = unix.Rmdir(path)
		}
		if err != nil && err != unix.ENOENT {
			de.add("rmdir %s: %v", path, err)
		}
	}
	rm(root, 0)
	if len(de.errs) > 0 {
		return errors.New(strings.Join(de.errs, "\n"))
	}
	return nil
}
