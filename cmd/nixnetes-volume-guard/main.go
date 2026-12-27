//go:build linux

package main

import (
	"fmt"
	"github.com/AlgoQX/nixnetes/internal/volumeguard"
	"os"
	"strconv"
	"strings"
)

func main() {
	// Invoked from inner.sh only after that script independently proved
	// mount/user/network/PID separation. No direct invocation on host root.
	if len(os.Args) != 5 || os.Getuid() != 0 {
		reject()
	}
	ns, e := os.Readlink("/proc/self/ns/user")
	if e != nil || ns == os.Args[2] || os.Args[2] == "" {
		reject()
	}
	mapping, e := os.ReadFile("/proc/self/uid_map")
	if e != nil {
		reject()
	}
	fields := strings.Fields(string(mapping))
	if len(fields) < 3 || fields[0] != "0" || fields[1] == "0" || fields[2] != "1" {
		reject()
	}
	dev, e := strconv.ParseUint(os.Args[3], 10, 64)
	if e != nil {
		reject()
	}
	ino, e := strconv.ParseUint(os.Args[4], 10, 64)
	if e != nil || ino == 0 {
		reject()
	}
	if e = volumeguard.Prepare(os.Args[1], dev, ino); e != nil {
		fmt.Fprintln(os.Stderr, "nixnetes volume guard: persistent volume preflight refused; data retained")
		os.Exit(1)
	}
}

func reject() {
	fmt.Fprintln(os.Stderr, "nixnetes volume guard: invalid isolated invocation")
	os.Exit(1)
}
