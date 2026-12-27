//go:build linux

// Package volumeguard validates a single deliberately allocated static
// local PostgreSQL data root. It is not a generic host path importer.
package volumeguard

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	// O_PATH is Linux-specific and lets us inspect a symlink or special
	// file without following it or opening a device/FIFO for IO.
	oPath      = 0x200000
	maxEntries = 250000
	maxDepth   = 64
	maxBytes   = uint64(1 << 30)
)

func MountID(fd int) (uint64, error) {
	f, e := os.Open(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if e != nil {
		return 0, e
	}
	defer f.Close()
	var id uint64
	s := bufio.NewScanner(io.LimitReader(f, 65536))
	for s.Scan() {
		if strings.HasPrefix(s.Text(), "mnt_id:") {
			if id != 0 {
				return 0, errors.New("ambiguous mount identity")
			}
			id, e = strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(s.Text(), "mnt_id:")), 10, 64)
			if e != nil || id == 0 {
				return 0, errors.New("invalid mount identity")
			}
		}
	}
	if s.Err() != nil || id == 0 {
		return 0, errors.New("missing mount identity")
	}
	return id, nil
}

func openDirPath(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, errors.New("noncanonical managed root")
	}
	fd, e := syscall.Open("/", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	for _, name := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, err := syscall.Openat(fd, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		syscall.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), path), nil
}

func OpenChild(parent *os.File, name string) (*os.File, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return nil, errors.New("invalid volume child")
	}
	fd, e := syscall.Openat(int(parent.Fd()), name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	return os.NewFile(uintptr(fd), name), nil
}

func Identity(f *os.File) (syscall.Stat_t, error) {
	var st syscall.Stat_t
	e := syscall.Fstat(int(f.Fd()), &st)
	return st, e
}

func SameMount(a, b *os.File) error {
	x, e := MountID(int(a.Fd()))
	if e != nil {
		return e
	}
	y, e := MountID(int(b.Fd()))
	if e != nil {
		return e
	}
	if x != y {
		return errors.New("volume crosses mount boundary")
	}
	return nil
}

// New or resumed volume root must be namespace-root-owned; the only
// allowed ownership transition is its private data group to UID/GID 999.
func Prepare(data string, dev, ino uint64) error {
	d, e := openDirPath(data)
	if e != nil {
		return e
	}
	defer d.Close()
	ds, e := Identity(d)
	if e != nil || ds.Uid != 0 || ds.Mode&07777 != 0700 {
		return errors.New("unowned data root")
	}
	p, e := OpenChild(d, "persistent")
	if e != nil {
		return e
	}
	defer p.Close()
	ps, e := Identity(p)
	if e != nil || ps.Uid != 0 || ps.Mode&07777 != 0700 {
		return errors.New("unowned volume parent")
	}
	if e = SameMount(d, p); e != nil {
		return e
	}
	v, e := OpenChild(p, "postgres")
	if e != nil {
		return e
	}
	defer v.Close()
	vs, e := Identity(v)
	if e != nil || vs.Uid != 0 || vs.Ino != ino || uint64(vs.Dev) != dev || ino == 0 {
		return errors.New("persistent volume identity mismatch")
	}
	if e = SameMount(p, v); e != nil {
		return e
	}
	mid, e := MountID(int(v.Fd()))
	if e != nil {
		return e
	}
	initial := vs.Mode&07777 == 0700 && vs.Gid == 0
	if !initial && (vs.Mode&07777 != 02770 || vs.Gid != 999) {
		return errors.New("unexpected persistent volume ownership or mode")
	}
	b := scanBudget{mount: mid, dev: dev}
	if e = b.walk(v, 0); e != nil {
		return e
	}
	if initial {
		if b.entries != 0 {
			return errors.New("uninitialized persistent volume not empty")
		}
		// Mutations are limited to the exact, checked volume directory in
		// the child user namespace. PostgreSQL writes its own PGDATA child.
		if e = syscall.Fchown(int(v.Fd()), 0, 999); e != nil {
			return e
		}
		if e = syscall.Fchmod(int(v.Fd()), 02770); e != nil {
			return e
		}
		st, e := Identity(v)
		if e != nil || st.Uid != 0 || st.Gid != 999 || st.Mode&07777 != 02770 || st.Ino != ino || uint64(st.Dev) != dev {
			return errors.New("persistent volume initialization readback failed")
		}
	}
	return nil
}

type scanBudget struct {
	mount, dev, bytes uint64
	entries           int
}

func (b *scanBudget) walk(dir *os.File, depth int) error {
	if depth > maxDepth {
		return errors.New("volume depth limit exceeded")
	}
	for {
		names, e := dir.Readdirnames(128)
		for _, name := range names {
			if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
				return errors.New("invalid volume entry")
			}
			b.entries++
			if b.entries > maxEntries {
				return errors.New("volume entry limit exceeded")
			}
			if err := b.entry(dir, name, depth); err != nil {
				return err
			}
		}
		if errors.Is(e, io.EOF) {
			return nil
		}
		if e != nil {
			return e
		}
	}
}

func (b *scanBudget) entry(parent *os.File, name string, depth int) error {
	fd, e := syscall.Openat(int(parent.Fd()), name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if e != nil {
		return e
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	st, e := Identity(f)
	if e != nil {
		return e
	}
	mid, e := MountID(fd)
	if e != nil {
		return e
	}
	if mid != b.mount || uint64(st.Dev) != b.dev {
		return errors.New("mount crossing inside persistent volume")
	}
	if e = b.validateEntry(st); e != nil {
		return e
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFREG:
		return nil
	case syscall.S_IFDIR:
		// Reopen relative to the already checked directory, not by path.
		n, e := syscall.Openat(fd, ".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
		if e != nil {
			return e
		}
		d := os.NewFile(uintptr(n), name)
		defer d.Close()
		dstat, e := Identity(d)
		if e != nil || st.Ino != dstat.Ino || st.Dev != dstat.Dev {
			return errors.New("volume directory identity changed")
		}
		if e = SameMount(f, d); e != nil {
			return e
		}
		return b.walk(d, depth+1)
	default:
		return errors.New("symlink or special file inside persistent volume")
	}
}

func (b *scanBudget) validateEntry(st syscall.Stat_t) error {
	if (st.Uid != 999 && st.Uid != 0) || (st.Gid != 999 && st.Gid != 0) || st.Mode&07022 != 0 {
		return errors.New("unexpected ownership or writable/special mode inside persistent volume")
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFREG:
		if st.Nlink != 1 || st.Size < 0 {
			return errors.New("linked or invalid persistent file")
		}
		if uint64(st.Size) > maxBytes-b.bytes {
			return errors.New("volume exceeds preflight logical-size bound; retain data for inspection")
		}
		b.bytes += uint64(st.Size)
		return nil
	case syscall.S_IFDIR:
		return nil
	default:
		return errors.New("symlink or special file inside persistent volume")
	}
}
