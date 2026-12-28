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

// Snapshot only a direct foreground terminal shared by stdin and stdout.
// A pipeline or redirected output delegates terminal ownership to another
// job (e.g. less); restoring its attributes would interfere with that job.
// Never open an unrelated terminal.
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

func snapshotClientTerminal(input io.Reader, output io.Writer) *clientTerminal {
	f, ok := input.(*os.File)
	out, outOK := output.(*os.File)
	if !ok || !outOK || f == nil || out == nil {
		return nil
	}
	inStat, err := f.Stat()
	if err != nil {
		return nil
	}
	outStat, err := out.Stat()
	if err != nil || !os.SameFile(inStat, outStat) {
		return nil
	}
	g, err := terminalForegroundGroup(f)
	if err != nil || g <= 0 || g != syscall.Getpgrp() {
		return nil
	}
	mode, err := terminalMode(f)
	if err != nil {
		return nil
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
	// A job-control handoff is not evidence of a broken terminal; the
	// new foreground owner may intentionally have entered raw mode.
	// Do not read or restore its modes and do not claim restoration.
	g, err := terminalForegroundGroup(t.input)
	if err != nil || t.group <= 0 || g != t.group || g != syscall.Getpgrp() {
		return nil
	}
	current, err := terminalMode(t.input)
	if err != nil {
		return errClientTerminalRestore
	}
	if current == t.before {
		return nil
	}
	// Recheck ownership immediately before the write.
	g, err = terminalForegroundGroup(t.input)
	if err != nil || g != t.group || g != syscall.Getpgrp() {
		return nil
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
