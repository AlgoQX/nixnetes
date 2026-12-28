//go:build linux

package cluster

import (
	"errors"
	"io"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// Snapshot only the inherited input descriptor, never open an unrelated TTY.
// Non-terminal readers continue through the ordinary client path.
type clientTerminal struct {
	input  *os.File
	before syscall.Termios
	group  int
}

var errClientTerminalRestore = errors.New("local terminal mode restoration could not be confirmed; if the terminal is unusable, run stty sane from its owning foreground shell")

func terminalIoctl(f *os.File, request uintptr, value unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(value))
	runtime.KeepAlive(f)
	if errno != 0 {
		return errno
	}
	return nil
}

func terminalMode(f *os.File) (mode syscall.Termios, err error) {
	err = terminalIoctl(f, syscall.TCGETS, unsafe.Pointer(&mode))
	return
}

func terminalForegroundGroup(f *os.File) (int, error) {
	var group int32
	err := terminalIoctl(f, syscall.TIOCGPGRP, unsafe.Pointer(&group))
	return int(group), err
}

func snapshotClientTerminal(input io.Reader) *clientTerminal {
	f, ok := input.(*os.File)
	if !ok || f == nil {
		return nil
	}
	mode, err := terminalMode(f)
	if err != nil {
		return nil
	}
	g, err := terminalForegroundGroup(f)
	if err != nil || g != syscall.Getpgrp() {
		g = 0
	}
	return &clientTerminal{f, mode, g}
}

// The direct pinned client has already been reaped. Preserve normal job
// control: never set attributes on a terminal whose foreground group is not
// still ours. An unchanged terminal needs no write. A hung/replaced terminal,
// detached job or SIGKILL of the wrapper itself is outside our guarantee.
func (t *clientTerminal) restore() error {
	if t == nil {
		return nil
	}
	current, err := terminalMode(t.input)
	if err != nil {
		return errClientTerminalRestore
	}
	if current == t.before {
		return nil
	}
	g, err := terminalForegroundGroup(t.input)
	if err != nil || t.group <= 0 || g != t.group || g != syscall.Getpgrp() {
		return errClientTerminalRestore
	}
	if err = terminalIoctl(t.input, syscall.TCSETS, unsafe.Pointer(&t.before)); err != nil {
		return errClientTerminalRestore
	}
	current, err = terminalMode(t.input)
	if err != nil || current != t.before {
		return errClientTerminalRestore
	}
	return nil
}
