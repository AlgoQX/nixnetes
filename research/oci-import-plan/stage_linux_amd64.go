//go:build linux && amd64

package ociplan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/AlgoQX/nixnetes/internal/volumeguard"
)

const stagingChild = "oci-staging"

// stageReviewed is an intentionally unexported research publication primitive.
// Its caller must already hold the cluster root lifecycle lock, verify an owned
// stopped generation and prove this directory is not watched by K3s. No runtime
// command is wired until these checks and a durable receipt journal are reviewed.
// Pending files are deliberately retained on any interrupted/uncertain outcome.
func stageReviewed(ctx context.Context, parent, stagedDir *os.File, archivePath string, options Options, beforePublish func() error) (Plan, error) {
	if beforePublish == nil || os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return Plan{}, errors.New("unprivileged staging requires an owned lifecycle recheck")
	}
	base := filepath.Base(archivePath)
	if !strings.HasSuffix(base, ".tar") || base == "k3s-airgap.tar" || base == "hello.tar" || strings.HasPrefix(base, ".pending-") {
		return Plan{}, errors.New("reviewed local .tar source required; system pins and pending files refused")
	}
	if e := checkStagingDir(parent, stagedDir); e != nil {
		return Plan{}, e
	}
	src, e := openArchive(archivePath)
	if e != nil {
		return Plan{}, e
	}
	defer func() { _ = src.Close() }()
	original, e := fileIdentity(src, productionLimits)
	if e != nil {
		return Plan{}, e
	}
	p, e := inspect(ctx, src, options, productionLimits)
	if e != nil {
		return Plan{}, e
	}
	if !sameFile(src, original) || !samePath(archivePath, original) {
		return Plan{}, errors.New("reviewed original changed")
	}
	// Reject any foreign content, including stale pending files, text lists,
	// system import names and existing archive collisions; no auto-adoption.
	names, e := stageNames(stagedDir)
	if e != nil || len(names) != 0 {
		return Plan{}, errors.New("staging inventory is not empty; inspect preserved contents")
	}
	var fs syscall.Statfs_t
	if e = syscall.Fstatfs(int(stagedDir.Fd()), &fs); e != nil || fs.Bsize <= 0 || fs.Bavail < uint64((p.ArchiveBytes+(64<<20)+fs.Bsize-1)/fs.Bsize) {
		return Plan{}, errors.New("staging disk headroom refused")
	}
	// Fixed pending name makes crash recovery explicit; never remove automatically.
	pending := ".pending-" + p.ArchiveSHA256
	fd, e := syscall.Openat(int(stagedDir.Fd()), pending, syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0600)
	if e != nil {
		return Plan{}, errors.New("exclusive pending creation refused")
	}
	dst := os.NewFile(uintptr(fd), "private-pending")
	defer func() { _ = dst.Close() }()
	if e = stagedDir.Sync(); e != nil {
		return Plan{}, errors.New("pending directory durability uncertain; inspect")
	}
	if e = copyExact(ctx, dst, io.NewSectionReader(src, 0, original.Size), original.Size, p.ArchiveSHA256); e != nil {
		return Plan{}, e
	}
	if !sameFile(src, original) || !samePath(archivePath, original) {
		return Plan{}, errors.New("reviewed original replaced during copy; staging pending preserved")
	}
	if e = dst.Sync(); e != nil {
		return Plan{}, errors.New("pending file durability uncertain; inspect")
	}
	inspected, e := inspect(ctx, dst, options, productionLimits)
	if e != nil || inspected != p {
		return Plan{}, errors.New("pending copy validation failed; inspect")
	}
	pendingID, e := fileIdentity(dst, productionLimits)
	if e != nil {
		return Plan{}, e
	}
	if e = beforePublish(); e != nil {
		return Plan{}, errors.New("lifecycle recheck refused; pending retained")
	}
	if ctx.Err() != nil {
		return Plan{}, ctx.Err()
	}
	if e = checkStagingDir(parent, stagedDir); e != nil {
		return Plan{}, e
	}
	if !sameFile(src, original) || !samePath(archivePath, original) || !sameFile(dst, pendingID) || !sameAt(stagedDir, pending, pendingID) {
		return Plan{}, errors.New("source or staging identity changed; pending retained")
	}
	names, e = stageNames(stagedDir)
	if e != nil || len(names) != 1 || names[0] != pending {
		return Plan{}, errors.New("staging inventory changed; pending retained")
	}
	if e = noReplace(int(stagedDir.Fd()), pending, p.StagedBasename); e != nil {
		return Plan{}, errors.New("no-replace staging publication refused; pending retained")
	}
	// A rename changes ctime; verify stable inode and full content, not old ctime.
	after, e := fileIdentity(dst, productionLimits)
	if e != nil || after.Dev != pendingID.Dev || after.Ino != pendingID.Ino || after.Size != pendingID.Size || !sameAt(stagedDir, p.StagedBasename, after) {
		return Plan{}, errors.New("staging publication identity uncertain; inspect")
	}
	if e = stagedDir.Sync(); e != nil {
		return Plan{}, errors.New("staging publication durability uncertain; inspect")
	}
	finalHash, n, e := hashStream(ctx, io.NewSectionReader(dst, 0, after.Size), after.Size)
	if e != nil || n != after.Size || finalHash != p.ArchiveSHA256 || !sameFile(dst, after) || !sameAt(stagedDir, p.StagedBasename, after) {
		return Plan{}, errors.New("staging publication content uncertain; inspect")
	}
	// Successful staging is not a runtime import or a durable external receipt.
	return p, nil
}

func checkStagingDir(parent, child *os.File) error {
	if parent == nil || child == nil {
		return errors.New("private staging descriptors required")
	}
	for _, f := range []*os.File{parent, child} {
		st, e := volumeguard.Identity(f)
		if e != nil || st.Mode&syscall.S_IFMT != syscall.S_IFDIR || st.Mode&07777 != 0700 || st.Uid != uint32(os.Getuid()) {
			return errors.New("private staging directory identity refused")
		}
	}
	if e := volumeguard.SameMount(parent, child); e != nil {
		return errors.New("staging crosses mount")
	}
	observed, e := volumeguard.OpenChild(parent, stagingChild)
	if e != nil {
		return errors.New("staging child path refused")
	}
	defer func() { _ = observed.Close() }()
	a, e := volumeguard.Identity(child)
	if e != nil {
		return e
	}
	b, e := volumeguard.Identity(observed)
	if e != nil || a.Dev != b.Dev || a.Ino != b.Ino || a.Nlink < 2 {
		return errors.New("staging child replaced")
	}
	return volumeguard.SameMount(child, observed)
}

func stageNames(dir *os.File) ([]string, error) {
	// Independent open file description: directory cursor must start at zero.
	fd, e := syscall.Openat(int(dir.Fd()), ".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	f := os.NewFile(uintptr(fd), "staging-inventory")
	defer func() { _ = f.Close() }()
	names, e := f.Readdirnames(2)
	if e != nil && e != io.EOF {
		return nil, e
	}
	return names, nil
}
func sameFile(f *os.File, expected syscall.Stat_t) bool {
	st, e := fileIdentity(f, productionLimits)
	return e == nil && st.Dev == expected.Dev && st.Ino == expected.Ino && st.Size == expected.Size && st.Ctim == expected.Ctim && st.Mtim == expected.Mtim && st.Mode == expected.Mode
}
func samePath(path string, expected syscall.Stat_t) bool {
	f, e := openArchive(path)
	if e != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	return sameFile(f, expected)
}
func sameAt(dir *os.File, name string, expected syscall.Stat_t) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return false
	}
	fd, e := syscall.Openat(int(dir.Fd()), name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if e != nil {
		return false
	}
	f := os.NewFile(uintptr(fd), "private-staging-entry")
	defer func() { _ = f.Close() }()
	return sameFile(f, expected)
}
func noReplace(fd int, old, new string) error {
	a, e := syscall.BytePtrFromString(old)
	if e != nil {
		return e
	}
	b, e := syscall.BytePtrFromString(new)
	if e != nil {
		return e
	}
	// Linux amd64 renameat2(RENAME_NOREPLACE). No overwrite fallback.
	_, _, errno := syscall.Syscall6(316, uintptr(fd), uintptr(unsafe.Pointer(a)), uintptr(fd), uintptr(unsafe.Pointer(b)), 1, 0)
	runtime.KeepAlive(a)
	runtime.KeepAlive(b)
	if errno != 0 {
		return errno
	}
	return nil
}

// copyExact keeps partial output private and never claims success on cancellation.
func copyExact(ctx context.Context, dst io.Writer, src io.Reader, size int64, expected string) error {
	h := sha256.New()
	n, e := io.Copy(io.MultiWriter(dst, h), &boundedReader{ctx: ctx, r: io.LimitReader(src, size+1)})
	if e != nil || ctx.Err() != nil || n != size || hex.EncodeToString(h.Sum(nil)) != expected {
		return errors.New("pending copy incomplete or changed; inspect preserved pending")
	}
	return nil
}
