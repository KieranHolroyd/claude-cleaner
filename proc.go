package main

/*
#include <libproc.h>
#include <sys/proc_info.h>
#include <string.h>

static int wt_pids(int *buf, int n) { return proc_listallpids(buf, n * (int)sizeof(int)); }

static int wt_cwd(int pid, char *buf, int n) {
	struct proc_vnodepathinfo vpi;
	if (proc_pidinfo(pid, PROC_PIDVNODEPATHINFO, 0, &vpi, sizeof(vpi)) <= 0) return -1;
	strlcpy(buf, vpi.pvi_cdir.vip_path, n);
	return 0;
}

static int wt_name(int pid, char *buf, int n) { return proc_name(pid, buf, n); }
*/
import "C"

import (
	"os"
	"strconv"
)

type procCwd struct{ path, who string }

// processCwds lists the working directory of every process we can inspect,
// straight from libproc (~1ms for hundreds of processes; lsof takes >1s).
func processCwds() []procCwd {
	pids := make([]C.int, 8192)
	n := int(C.wt_pids(&pids[0], C.int(len(pids))))
	self := os.Getpid()
	var out []procCwd
	var buf [C.MAXPATHLEN]C.char
	var name [256]C.char
	for i := 0; i < n && i < len(pids); i++ {
		pid := int(pids[i])
		if pid <= 0 || pid == self {
			continue
		}
		if C.wt_cwd(C.int(pid), &buf[0], C.int(len(buf))) != 0 {
			continue
		}
		p := C.GoString(&buf[0])
		if p == "" || p == "/" {
			continue
		}
		cmd := "?"
		if C.wt_name(C.int(pid), &name[0], C.int(len(name))) > 0 {
			cmd = C.GoString(&name[0])
		}
		out = append(out, procCwd{p, cmd + " (pid " + strconv.Itoa(pid) + ")"})
	}
	return out
}
