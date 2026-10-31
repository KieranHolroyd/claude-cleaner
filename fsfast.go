package main

/*
#include <sys/attr.h>
#include <sys/vnode.h>
#include <unistd.h>
#include <stddef.h>
#include <fcntl.h>
#include <sys/param.h>

static int wt_getpath(int fd, char *buf) { return fcntl(fd, F_GETPATH, buf); }

// One getattrlistbulk(2) call returns name, type, link count and allocated
// size for many directory entries at once — no per-file stat() syscalls.
static int wt_bulk(int fd, void *buf, size_t bufsize) {
	struct attrlist al = {0};
	al.bitmapcount = ATTR_BIT_MAP_COUNT;
	al.commonattr = ATTR_CMN_RETURNED_ATTRS | ATTR_CMN_NAME | ATTR_CMN_ERROR | ATTR_CMN_OBJTYPE;
	al.fileattr = ATTR_FILE_LINKCOUNT | ATTR_FILE_ALLOCSIZE;
	return getattrlistbulk(fd, &al, buf, bufsize, 0);
}
*/
import "C"

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	vREG = 1
	vDIR = 2
	vLNK = 5
)

const (
	attrCmnName  = 0x00000001
	attrCmnType  = 0x00000008
	attrCmnError = 0x20000000
	attrFileLink = 0x00000001
	attrFileSize = 0x00000004
)

type dirent struct {
	name  string
	typ   uint32
	nlink uint32
	alloc int64
}

const bulkBufSize = 256 << 10

var bufPool = sync.Pool{New: func() any { b := make([]byte, bulkBufSize); return &b }}

// readDirBulk enumerates every entry in the open directory fd. Volumes
// without getattrlistbulk support (some exFAT/SMB/NFS) fall back to
// readdir + fstatat.
func readDirBulk(fd int, out []dirent) ([]dirent, error) {
	got, err := readDirAttr(fd, out)
	if err == unix.ENOTSUP || err == unix.EINVAL || err == unix.ENOSYS {
		return readDirPortable(fd, out[:0])
	}
	return got, err
}

func readDirPortable(fd int, out []dirent) ([]dirent, error) {
	dup, err := unix.Dup(fd)
	if err != nil {
		return out, err
	}
	f := os.NewFile(uintptr(dup), "")
	defer f.Close()
	if _, err := f.Seek(0, 0); err != nil {
		return out, err
	}
	names, err := f.Readdirnames(-1)
	for _, n := range names {
		var st unix.Stat_t
		if unix.Fstatat(fd, n, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
			continue
		}
		d := dirent{name: n, nlink: uint32(st.Nlink), alloc: st.Blocks * 512}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			d.typ = vDIR
		case unix.S_IFLNK:
			d.typ = vLNK
		case unix.S_IFREG:
			d.typ = vREG
		}
		out = append(out, d)
	}
	return out, err
}

func readDirAttr(fd int, out []dirent) ([]dirent, error) {
	bp := bufPool.Get().(*[]byte)
	defer bufPool.Put(bp)
	buf := *bp
	le := binary.LittleEndian
	for {
		n, err := C.wt_bulk(C.int(fd), unsafe.Pointer(&buf[0]), C.size_t(len(buf)))
		if n < 0 {
			if e, ok := err.(unix.Errno); ok && e == unix.EINTR {
				continue
			}
			return out, err
		}
		if n == 0 {
			return out, nil
		}
		off := 0
		for i := 0; i < int(n); i++ {
			if off+4 > len(buf) {
				break
			}
			rec := buf[off:]
			length := int(le.Uint32(rec))
			if length < 24 || off+length > len(buf) {
				return out, unix.EIO // malformed record; never index past it
			}
			rec = rec[:length]
			p := 4
			common := le.Uint32(rec[p:])
			file := le.Uint32(rec[p+12:])
			p += 20 // attribute_set_t
			var d dirent
			if common&attrCmnError != 0 {
				p += 4 // per-entry error; we still get the name and try to act on it
			}
			if common&attrCmnName != 0 && p+8 <= length {
				nameOff := int(int32(le.Uint32(rec[p:])))
				nameLen := int(le.Uint32(rec[p+4:]))
				start := p + nameOff
				if nameLen > 1 && start >= 0 && start+nameLen <= length {
					d.name = string(rec[start : start+nameLen-1]) // drop NUL
				}
				p += 8
			}
			if common&attrCmnType != 0 && p+4 <= length {
				d.typ = le.Uint32(rec[p:])
				p += 4
			}
			if file&attrFileLink != 0 && p+4 <= length {
				d.nlink = le.Uint32(rec[p:])
				p += 4
			}
			if file&attrFileSize != 0 && p+8 <= length {
				d.alloc = int64(le.Uint64(rec[p:]))
				p += 8
			}
			if d.name != "" {
				out = append(out, d)
			}
			off += length
		}
	}
}

var canonCache sync.Map

// canonical returns the path as the filesystem spells it (true case on
// case-insensitive APFS, symlinks like /var → /private/var resolved).
// Missing tails are kept as given, after canonicalising the existing prefix.
func canonical(p string) string {
	if p == "" || p == "/" {
		return p
	}
	p = filepath.Clean(p)
	if v, ok := canonCache.Load(p); ok {
		return v.(string)
	}
	out := ""
	if fd, err := unix.Open(p, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0); err == nil {
		var buf [C.MAXPATHLEN]C.char
		if C.wt_getpath(C.int(fd), &buf[0]) == 0 {
			out = C.GoString(&buf[0])
		}
		unix.Close(fd)
	}
	if out == "" {
		out = filepath.Join(canonical(filepath.Dir(p)), filepath.Base(p))
	}
	canonCache.Store(p, out)
	return out
}

func openDir(path string) (int, error) {
	for {
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.EINTR {
			continue
		}
		return fd, err
	}
}

// freed returns the bytes actually reclaimed by deleting this entry:
// hard-linked files (pnpm/bun stores) free nothing until the last link goes.
func (d *dirent) freed() int64 {
	if d.typ == vDIR || d.nlink > 1 {
		return 0
	}
	return d.alloc
}
