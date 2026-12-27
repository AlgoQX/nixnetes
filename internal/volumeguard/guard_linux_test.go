//go:build linux

package volumeguard

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestDirectoryNoFollowAndMountIdentity(t *testing.T) {
	base := t.TempDir()
	if e := os.Mkdir(filepath.Join(base, "child"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(filepath.Join(base, "child"), filepath.Join(base, "link")); e != nil {
		t.Fatal(e)
	}
	d, e := openDirPath(base)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	c, e := OpenChild(d, "child")
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if e = SameMount(d, c); e != nil {
		t.Fatal(e)
	}
	if f, e := OpenChild(d, "link"); e == nil {
		f.Close()
		t.Fatal("followed directory symlink")
	}
	if f, e := OpenChild(d, ".."); e == nil {
		f.Close()
		t.Fatal("allowed escape")
	}
}
func TestPersistentEntryConstraints(t *testing.T) {
	// Fixture runs ordinary UID, not namespace root. O_PATH refuses to
	// follow symlinks or open a FIFO; validate the pure entry policy too.
	b := scanBudget{}
	base := syscall.Stat_t{Mode: syscall.S_IFREG | 0600, Uid: 999, Gid: 999, Nlink: 1, Size: 42}
	if e := b.validateEntry(base); e != nil || b.bytes != 42 {
		t.Fatal("valid regular fixture refused", e)
	}
	for _, mutate := range []func(*syscall.Stat_t){
		func(s *syscall.Stat_t) { s.Nlink = 2 },
		func(s *syscall.Stat_t) { s.Mode = syscall.S_IFLNK | 0777 },
		func(s *syscall.Stat_t) { s.Mode = syscall.S_IFIFO | 0600 },
		func(s *syscall.Stat_t) { s.Mode = syscall.S_IFREG | 0666 },
		func(s *syscall.Stat_t) { s.Uid = 1000 },
		func(s *syscall.Stat_t) { s.Size = int64(maxBytes) },
	} {
		x := base
		mutate(&x)
		if b.validateEntry(x) == nil {
			t.Fatalf("unsafe entry accepted: %#v", x)
		}
	}
}
