//go:build linux

package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// All fixtures allocate their own disposable PTY. The test never operates
// on the real user's terminal, launches an external command or signals its
// own process group.
func fixturePTY(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("isolated PTY unavailable: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	var unlock int32
	if err = terminalIoctl(master, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil {
		t.Fatal(err)
	}
	var number uint32
	if err = terminalIoctl(master, syscall.TIOCGPTN, unsafe.Pointer(&number)); err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { slave.Close() })
	return master, slave
}

func TestClientTerminalRawChildFixture(t *testing.T) {
	if os.Getenv("NIXNETES_TEST_RAW_CHILD") != "1" {
		return
	}
	mode, err := terminalMode(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	mode.Lflag &^= syscall.ICANON | syscall.ECHO | syscall.ISIG
	if err = terminalIoctl(os.Stdin, syscall.TCSETS, unsafe.Pointer(&mode)); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(os.Getenv("NIXNETES_TEST_RAW_MARKER"), []byte("raw"), 0600); err != nil {
		t.Fatal(err)
	}
	switch os.Getenv("NIXNETES_TEST_RAW_MODE") {
	case "success":
		os.Exit(0)
	case "failure":
		os.Exit(7)
	default:
		time.Sleep(20 * time.Second)
	}
}

func TestClientTerminalWrapperFixture(t *testing.T) {
	if os.Getenv("NIXNETES_TEST_TTY_WRAPPER") != "1" {
		return
	}
	mode := os.Getenv("NIXNETES_TEST_RAW_MODE")
	before, err := terminalMode(os.Stdin)
	if err != nil || before.Lflag&(syscall.ICANON|syscall.ECHO|syscall.ISIG) == 0 {
		t.Fatal("initial canonical terminal required", err)
	}
	guard := snapshotClientTerminal(os.Stdin)
	if guard == nil || guard.group != syscall.Getpgrp() {
		t.Fatal("owned foreground terminal not observed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lock, err := os.OpenFile(filepath.Join(t.TempDir(), "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	marker := filepath.Join(t.TempDir(), "raw")
	if mode == "cancel" {
		go func() {
			for !contextExpired(ctx) {
				if _, e := os.Stat(marker); e == nil {
					cancel()
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cutoff := time.Time{}
	wall := 3 * time.Second
	if mode == "cutoff" {
		cutoff = time.Now().Add(2 * time.Second)
	}
	e := runUserClient(ctx, &location{lock: lock}, exe, []string{"-test.run=^TestClientTerminalRawChildFixture$"}, []string{
		"NIXNETES_TEST_RAW_CHILD=1", "NIXNETES_TEST_RAW_MARKER=" + marker, "NIXNETES_TEST_RAW_MODE=" + mode,
	}, os.Stdin, io.Discard, io.Discard, wall, cutoff)
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("child did not actually set raw mode", err)
	}
	if mode == "success" && e != nil {
		t.Fatal(e)
	}
	if mode == "failure" {
		var ex *exec.ExitError
		if !errors.As(e, &ex) || ex.ExitCode() != 7 {
			t.Fatal(e)
		}
	}
	if mode == "timeout" || mode == "cutoff" {
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatal(e)
		}
	}
	if mode == "cancel" && !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if errors.Is(e, errClientTerminalRestore) {
		t.Fatal(e)
	}
	after, err := terminalMode(os.Stdin)
	if err != nil || after != before {
		t.Fatalf("terminal not restored after %s: %v", mode, err)
	}
}

func TestUserClientRestoresOwnedPTY(t *testing.T) {
	for _, mode := range []string{"success", "failure", "timeout", "cancel", "cutoff"} {
		t.Run(mode, func(t *testing.T) {
			_, slave := fixturePTY(t)
			before, err := terminalMode(slave)
			if err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestClientTerminalWrapperFixture$", "-test.v")
			cmd.Env = append(os.Environ(), "NIXNETES_TEST_TTY_WRAPPER=1", "NIXNETES_TEST_RAW_MODE="+mode)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
			cmd.Stdin = slave
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatal(err, string(out))
			}
			after, err := terminalMode(slave)
			if err != nil || after != before {
				t.Fatal("outer PTY mode not restored", err)
			}
		})
	}
}

func TestClientTerminalNonForegroundRefusesWrite(t *testing.T) {
	_, slave := fixturePTY(t)
	before, err := terminalMode(slave)
	if err != nil {
		t.Fatal(err)
	}
	guard := snapshotClientTerminal(slave)
	if guard == nil || guard.group != 0 {
		t.Fatal("fixture unexpectedly controls PTY")
	}
	changed := before
	changed.Lflag &^= syscall.ECHO
	if err = terminalIoctl(slave, syscall.TCSETS, unsafe.Pointer(&changed)); err != nil {
		t.Fatal(err)
	}
	if err = guard.restore(); !errors.Is(err, errClientTerminalRestore) {
		t.Fatal("unowned foreground changed", err)
	}
	after, err := terminalMode(slave)
	if err != nil || after != changed {
		t.Fatal("unowned terminal was modified", err)
	}
	if snapshotClientTerminal(strings.NewReader("hello")) != nil {
		t.Fatal("nonterminal stored")
	}
}
