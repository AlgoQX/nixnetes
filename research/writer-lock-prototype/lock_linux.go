//go:build linux

// Package writerlock is a disconnected research primitive. It is not wired
// into schema 6, the runtime, or the existing PostgreSQL harness. Do not use
// it as proof of PostgreSQL lifetime or Kubernetes consumer exclusivity.
package writerlock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/AlgoQX/nixnetes/internal/volumeguard"
)

// identity checks an already-open descriptor, never a pathname. The lock
// directory is not writable by the database identity, and the lock inode is
// not writable by anyone except a trusted namespace-root owner overriding
// its mode. Linux local flock works on a read-only descriptor.
func identity(f *os.File, uid, gid, mode uint32, directory bool) (syscall.Stat_t, error) {
	s, err := volumeguard.Identity(f)
	kind := uint32(syscall.S_IFREG)
	if directory {
		kind = syscall.S_IFDIR
	}
	if err != nil || s.Uid != uid || s.Gid != gid || s.Mode&syscall.S_IFMT != kind || s.Mode&07777 != mode ||
		s.Ino == 0 || (!directory && (s.Nlink != 1 || s.Size != 0)) {
		return syscall.Stat_t{}, errors.New("writer lock layout identity refused")
	}
	return s, nil
}

func openRoot(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, errors.New("writer lock root must be real canonical absolute path")
	}
	d, err := os.Open("/")
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, e := volumeguard.OpenChild(d, name)
		_ = d.Close()
		if e != nil {
			return nil, e
		}
		d = next
	}
	return d, nil
}

func openFile(dir *os.File) (*os.File, error) {
	fd, err := syscall.Openat(int(dir.Fd()), "writer.lock", syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "writer.lock"), nil
}

// Deliberately refuse unverified filesystems. ext2/3/4 share this magic;
// actual stable profile would require a reviewed ext4 mount and independent
// native flock proof, not magic alone.
func fsAllowed(magic uint64) bool { return magic == 0xef53 }

// Held has an unexported descriptor: another open file cannot accidentally
// be passed to ExecHeld as if it represented this lock.
type Held struct{ file *os.File }

func (h *Held) Close() error {
	if h == nil || h.file == nil {
		return errors.New("no held lock")
	}
	return h.file.Close()
}
func (h *Held) Fd() uintptr {
	if h == nil || h.file == nil {
		return ^uintptr(0)
	}
	return h.file.Fd()
}

// RecordedIdentity must come from the trusted provisioning transaction,
// not from rediscovering whatever pathname happens to exist at startup.
type RecordedIdentity struct{ Dev, Inode uint64 }

func (id RecordedIdentity) matches(st syscall.Stat_t) bool {
	return id.Inode != 0 && uint64(st.Dev) == id.Dev && st.Ino == id.Inode
}

type Layout struct {
	TrustedUID, Group, WorkloadUID      uint32
	Root, Data, LockDirectory, LockFile RecordedIdentity
}

// Acquire is deliberately narrow, read-only apart from the kernel advisory
// lock. It never creates/chmods/chowns/removes anything and never opens data
// files. The caller must have a new dedicated owner-controlled layout:
// root 0750 trusted:group; pgdata 0700 workload:group; writer-lock 0550
// trusted:group; writer.lock 0440 trusted:group, empty and single-link.
// Host and namespace trusted owner are outside this threat model. Same-UID
// tampering must not be portrayed as prevented.
func Acquire(root string, layout Layout) (*Held, error) {
	d, err := openRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	ds, err := identity(d, layout.TrustedUID, layout.Group, 0750, true)
	if err != nil || !layout.Root.matches(ds) {
		return nil, errors.New("writer volume recorded root identity changed")
	}
	var fs syscall.Statfs_t
	if err = syscall.Fstatfs(int(d.Fd()), &fs); err != nil || !fsAllowed(uint64(fs.Type)) {
		return nil, errors.New("writer lock backing filesystem unsupported")
	}
	data, err := volumeguard.OpenChild(d, "pgdata")
	if err != nil {
		return nil, err
	}
	defer func() { _ = data.Close() }()
	if dataID, e := identity(data, layout.WorkloadUID, layout.Group, 0700, true); e != nil || !layout.Data.matches(dataID) {
		return nil, errors.New("writer volume recorded data identity changed")
	}
	if err = volumeguard.SameMount(d, data); err != nil {
		return nil, err
	}
	lockDir, err := volumeguard.OpenChild(d, "writer-lock")
	if err != nil {
		return nil, err
	}
	defer func() { _ = lockDir.Close() }()
	if lockID, e := identity(lockDir, layout.TrustedUID, layout.Group, 0550, true); e != nil || !layout.LockDirectory.matches(lockID) {
		return nil, errors.New("writer volume recorded lock directory changed")
	}
	if err = volumeguard.SameMount(d, lockDir); err != nil {
		return nil, err
	}
	f, err := openFile(lockDir)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Held, error) { _ = f.Close(); return nil, err }
	st, err := identity(f, layout.TrustedUID, layout.Group, 0440, false)
	if err != nil || uint64(st.Dev) != uint64(ds.Dev) || !layout.LockFile.matches(st) {
		return fail(errors.New("writer lock file differs from trusted volume"))
	}
	if err = volumeguard.SameMount(lockDir, f); err != nil {
		return fail(err)
	}
	// No wait, no stale-PID heuristic, no fallback to a different inode.
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fail(fmt.Errorf("writer lock unavailable: %w", err))
	}
	// Re-open fixed name beneath the anchored directory after acquiring.
	// Even an observed replacement aborts rather than locking two inodes.
	check, err := openFile(lockDir)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = check.Close() }()
	again, err := identity(check, layout.TrustedUID, layout.Group, 0440, false)
	if err != nil || again.Dev != st.Dev || again.Ino != st.Ino || volumeguard.SameMount(f, check) != nil {
		return fail(errors.New("writer lock identity changed"))
	}
	return &Held{file: f}, nil
}

// ExecHeld is a synthetic process-lifetime primitive: the FD associated
// with the actual flock remains open through exec in the same PID. This is
// only valid for an exact reviewed application that never closes it while
// acting as writer. PostgreSQL image/entrypoint/initdb/postmaster FD lifetime
// has NOT been proven. No generic production command is supplied here.
func ExecHeld(f *Held, exe string, argv, env []string) error {
	if f == nil || f.file == nil || !filepath.IsAbs(exe) || filepath.Clean(exe) != exe || len(argv) == 0 || argv[0] != exe {
		return errors.New("writer exec invocation refused")
	}
	fd := f.Fd()
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
	if errno != 0 {
		return errno
	}
	_, _, errno = syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_SETFD, flags&^syscall.FD_CLOEXEC)
	if errno != 0 {
		return errno
	}
	recheck, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
	if errno != 0 || recheck&syscall.FD_CLOEXEC != 0 {
		return errors.New("writer lock cannot survive exec")
	}
	err := syscall.Exec(exe, argv, env)
	runtime.KeepAlive(f)
	return err // caller must close and refuse if exec failed
}
