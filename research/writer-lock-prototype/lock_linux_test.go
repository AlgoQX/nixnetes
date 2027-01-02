//go:build linux

package writerlock

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func fixture(t *testing.T) (string, Layout) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "volume")
	if e := os.Mkdir(root, 0750); e != nil {
		t.Fatal(e)
	}
	for name, mode := range map[string]os.FileMode{"pgdata": 0700, "writer-lock": 0700} {
		if e := os.Mkdir(filepath.Join(root, name), mode); e != nil {
			t.Fatal(e)
		}
	}
	lock := filepath.Join(root, "writer-lock", "writer.lock")
	if e := os.WriteFile(lock, nil, 0440); e != nil {
		t.Fatal(e)
	}
	for name, mode := range map[string]os.FileMode{root: 0750, lock: 0440, filepath.Dir(lock): 0550} {
		if e := os.Chmod(name, mode); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(lock), 0700) })
	record := func(path string) RecordedIdentity {
		var s syscall.Stat_t
		if err := syscall.Lstat(path, &s); err != nil {
			t.Fatal(err)
		}
		return RecordedIdentity{Dev: uint64(s.Dev), Inode: s.Ino}
	}
	return root, Layout{TrustedUID: uint32(os.Getuid()), Group: uint32(os.Getgid()), WorkloadUID: uint32(os.Getuid()),
		Root: record(root), Data: record(filepath.Join(root, "pgdata")), LockDirectory: record(filepath.Dir(lock)), LockFile: record(lock)}

}

func TestLayoutRefusals(t *testing.T) {
	for _, mode := range []string{"writable-root", "writable-lock-dir", "writable-lock", "nonempty-lock", "symlink-lock", "hardlink-lock", "symlink-data", "wrong-identity", "replaced-lock", "unrecorded-lock", "replaced-root", "unrecorded-data"} {
		t.Run(mode, func(t *testing.T) {
			root, layout := fixture(t)
			dir := filepath.Join(root, "writer-lock")
			lock := filepath.Join(dir, "writer.lock")
			if e := os.Chmod(dir, 0750); e != nil {
				t.Fatal(e)
			}
			var e error
			switch mode {
			case "writable-root":
				e = os.Chmod(root, 0770)
			case "writable-lock-dir":
				e = os.Chmod(dir, 0770)
			case "writable-lock":
				e = os.Chmod(lock, 0640)
			case "nonempty-lock":
				e = os.Chmod(lock, 0640)
				if e == nil {
					e = os.WriteFile(lock, []byte("owned"), 0640)
				}
				if e == nil {
					e = os.Chmod(lock, 0440)
				}
			case "symlink-lock":
				e = os.Rename(lock, lock+".original")
				if e == nil {
					e = os.Symlink(lock+".original", lock)
				}
			case "hardlink-lock":
				e = os.Link(lock, lock+".other")
			case "symlink-data":
				p := filepath.Join(root, "pgdata")
				e = os.Rename(p, p+".original")
				if e == nil {
					e = os.Symlink(p+".original", p)
				}
			case "wrong-identity":
				layout.Group++
			case "replaced-lock":
				e = os.Rename(lock, lock+".original")
				if e == nil {
					e = os.WriteFile(lock, nil, 0440)
				}
				if e == nil {
					e = os.Chmod(lock, 0440)
				}
			case "unrecorded-lock":
				layout.LockFile = RecordedIdentity{}
			case "replaced-root":
				layout.Root.Inode++
			case "unrecorded-data":
				layout.Data = RecordedIdentity{}
			}
			if e != nil {
				t.Fatal(e)
			}
			if mode != "writable-lock-dir" {
				if e := os.Chmod(dir, 0550); e != nil {
					t.Fatal(e)
				}
			}
			f, e := Acquire(root, layout)
			if f != nil {
				_ = f.Close()
			}
			if e == nil {
				t.Fatal("unsafe writer lock layout accepted")
			}
		})
	}
}

func TestFilesystemAllowlist(t *testing.T) {
	if !fsAllowed(0xef53) {
		t.Fatal("fixture local ext-family unsupported")
	}
	for _, bad := range []uint64{0x01021994, 0x858458f6, 0x794c7630, 0x6969, 0xff534d42, 0x58465342, 0x9123683e} {
		if fsAllowed(bad) {
			t.Fatal("unverified filesystem accepted")
		}
	}
}

func TestLockContentionAndExecLifetime(t *testing.T) {
	root, layout := fixture(t)
	// Local two-descriptor refusal sanity; does not open any database file.
	first, e := Acquire(root, layout)
	if e != nil {
		t.Fatal(e)
	}
	if f, e := Acquire(root, layout); f != nil || !errors.Is(e, syscall.EWOULDBLOCK) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("parallel lock accepted or unexpected failure: %v", e)
	}
	if e = first.Close(); e != nil {
		t.Fatal(e)
	}
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(exe, "-test.run=^TestWriterExecProcessFixture$")
	record, e := json.Marshal(layout)
	if e != nil {
		t.Fatal(e)
	}
	cmd.Env = append(os.Environ(), "NN_WRITER_FIXTURE=acquire", "NN_WRITER_ROOT="+root, "NN_WRITER_LAYOUT="+string(record))
	pipe, e := cmd.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	lines := make(chan string, 1)
	go func() {
		b := bufio.NewScanner(pipe)
		if b.Scan() {
			lines <- b.Text()
		} else {
			lines <- ""
		}
	}()
	select {
	case line := <-lines:
		// Actual lock holder is the same exec-replaced PID as cmd.Process,
		// not a detached supervisor or a PID-file observation.
		if line != fmt.Sprintf("HELD pid=%d", cmd.Process.Pid) {
			t.Fatal("exec fixture lock not proven", line)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("exec fixture timed out")
	}
	f, e := Acquire(root, layout)
	if f != nil {
		_ = f.Close()
	}
	if !errors.Is(e, syscall.EWOULDBLOCK) {
		t.Fatal("lock not held after exec", e)
	}
	// Kill only this exact synthetic child, reap it; demonstrate lock
	// release on real process death, not on signal request or stale PID.
	if e = cmd.Process.Kill(); e != nil {
		t.Fatal(e)
	}
	e = cmd.Wait()
	reaped = true
	var exit *exec.ExitError
	if !errors.As(e, &exit) || !exit.Sys().(syscall.WaitStatus).Signaled() || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal("synthetic child death not verified", e)
	}
	f, e = Acquire(root, layout)
	if e != nil {
		t.Fatal("lock unavailable after reaped death", e)
	}
	_ = f.Close()
}

func TestWriterExecProcessFixture(t *testing.T) {
	stage := os.Getenv("NN_WRITER_FIXTURE")
	if stage == "" {
		return
	}
	if stage == "held" {
		fd, e := strconv.Atoi(os.Getenv("NN_WRITER_FD"))
		if e != nil {
			os.Exit(4)
		}
		info, e := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
		if e != nil || !strings.Contains(string(info), "FLOCK") || !strings.Contains(string(info), "WRITE") {
			os.Exit(5)
		}
		fmt.Printf("HELD pid=%d\n", os.Getpid())
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	if stage != "acquire" {
		os.Exit(6)
	}
	var layout Layout
	if json.Unmarshal([]byte(os.Getenv("NN_WRITER_LAYOUT")), &layout) != nil {
		os.Exit(11)
	}
	f, e := Acquire(os.Getenv("NN_WRITER_ROOT"), layout)
	if e != nil {
		os.Exit(7)
	}
	defer func() { _ = f.Close() }()
	exe, e := os.Executable()
	if e != nil {
		os.Exit(8)
	}
	env := append(os.Environ(), "NN_WRITER_FIXTURE=held", "NN_WRITER_FD="+strconv.FormatUint(uint64(f.Fd()), 10))
	// Avoid duplicate env keys; exec's environ order is not a proof.
	env2 := make([]string, 0, len(env))
	for _, entry := range env {
		if entry != "NN_WRITER_FIXTURE=acquire" {
			env2 = append(env2, entry)
		}
	}
	if ExecHeld(f, exe, []string{exe, "-test.run=^TestWriterExecProcessFixture$"}, env2) != nil {
		os.Exit(9)
	}
	os.Exit(10)
}
