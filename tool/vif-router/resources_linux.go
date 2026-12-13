package main

import (
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// readNode reads what the machine gives the router: its cgroup's memory, the
// machine's, and the descriptors it may hold. A cgroup v2 hierarchy alone tells a
// limit; under any other the machine's available memory bounds the router.
func readNode() node {
	n := readNodeAt("/proc", "/sys/fs/cgroup")
	var files syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &files) == nil && files.Cur < 1<<62 {
		n.files = int64(files.Cur)
	}
	return n
}

// readNodeAt reads the memory figures under proc and cgroup, a test's to stand in.
func readNodeAt(proc, cgroup string) node {
	var n node
	for _, line := range lines(filepath.Join(proc, "meminfo")) {
		// "MemAvailable:   16107116 kB"
		if f := strings.Fields(line); len(f) >= 2 {
			switch kb, _ := strconv.ParseInt(f[1], 10, 64); f[0] {
			case "MemTotal:":
				n.total = kb << 10
			case "MemAvailable:":
				n.available = kb << 10
			}
		}
	}
	// statm counts pages: its second field is the resident set.
	if f := strings.Fields(strings.Join(lines(filepath.Join(proc, "self", "statm")), " ")); len(f) >= 2 {
		pages, _ := strconv.ParseInt(f[1], 10, 64)
		n.self = pages * int64(os.Getpagesize())
	}
	// The unified hierarchy's line is "0::<path>"; a limit on any cgroup from there
	// up binds the router, the tightest first.
	for _, line := range lines(filepath.Join(proc, "self", "cgroup")) {
		own, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue
		}
		for dir := path.Clean("/" + own); ; dir = path.Dir(dir) {
			limit := number(filepath.Join(cgroup, dir, "memory.max"))
			if limit > 0 && (n.limit == 0 || limit < n.limit) {
				n.limit, n.used = limit, number(filepath.Join(cgroup, dir, "memory.current"))
			}
			if dir == "/" {
				break
			}
		}
	}
	return n
}
