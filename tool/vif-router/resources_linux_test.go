package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestTheTightestLimitOverTheRoutersCgroupIsItsOwn: a limit on the router's cgroup
// or on any above it binds the router, the tightest with what that cgroup holds; an
// unlimited one says nothing, and the machine's memory is read beside it.
func TestTheTightestLimitOverTheRoutersCgroupIsItsOwn(t *testing.T) {
	proc, cgroup := t.TempDir(), t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(proc, "meminfo"), "MemTotal:        8000000 kB\nMemFree:          100 kB\nMemAvailable:    3000000 kB\n")
	write(filepath.Join(proc, "self", "statm"), "5000 1000 300 1 0 800 0\n")
	write(filepath.Join(proc, "self", "cgroup"), "0::/system.slice/vif-router.service\n")
	write(filepath.Join(cgroup, "system.slice", "vif-router.service", "memory.max"), "max\n")
	write(filepath.Join(cgroup, "system.slice", "vif-router.service", "memory.current"), "111\n")
	n := readNodeAt(proc, cgroup)
	if n.limit != 0 || n.total != 8000000<<10 || n.available != 3000000<<10 || n.self != 1000*int64(os.Getpagesize()) {
		t.Fatalf("an unlimited cgroup read as %+v", n)
	}
	write(filepath.Join(cgroup, "system.slice", "vif-router.service", "memory.max"), "268435456\n")
	write(filepath.Join(cgroup, "system.slice", "memory.max"), "134217728\n")
	write(filepath.Join(cgroup, "system.slice", "memory.current"), "222\n")
	write(filepath.Join(cgroup, "memory.max"), "max\n")
	if n := readNodeAt(proc, cgroup); n.limit != 134217728 || n.used != 222 {
		t.Fatalf("the tighter limit above was not the router's: %+v", n)
	}
}
