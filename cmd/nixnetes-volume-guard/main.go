//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/AlgoQX/nixnetes/internal/volumeguard"
)

func number(s string, nonzero bool) uint64 {
	n, e := strconv.ParseUint(s, 10, 64)
	if e != nil || strconv.FormatUint(n, 10) != s || (nonzero && n == 0) {
		reject()
	}
	return n
}

func main() {
	// Never mutate in the initial host user namespace. The full actual
	// UID/GID map must match the expected generation in either helper path.
	if os.Getuid() != 0 || os.Getgid() != 0 || os.Geteuid() != 0 || os.Getegid() != 0 {
		reject()
	}
	if len(os.Args) == 9 && os.Args[1] == "cleanup" {
		data, rm, digest := os.Args[2], os.Args[3], os.Args[4]
		if !filepath.IsAbs(rm) || filepath.Clean(rm) != rm ||
			!strings.HasPrefix(rm, "/nix/store/") || !strings.HasSuffix(rm, "/bin/rm") ||
			volumeguard.VerifyCurrentMapping(digest) != nil {
			reject()
		}
		if volumeguard.CheckCleanupIdentity(data, number(os.Args[5], false), number(os.Args[6], true), number(os.Args[7], false), number(os.Args[8], false)) != nil {
			reject()
		}
		// Preserve the same PID/mutation lifecycle as the prior direct rm:
		// no fork, no child wrapper and no shell interpretation.
		if syscall.Exec(rm, []string{rm, "--one-file-system", "-rf", "--", data}, os.Environ()) != nil {
			reject()
		}
		return
	}
	// Invoked from inner.sh only after it independently proved
	// mount/user/network/PID separation.
	if len(os.Args) != 6 {
		reject()
	}
	ns, e := os.Readlink("/proc/self/ns/user")
	if e != nil || ns == os.Args[2] || os.Args[2] == "" ||
		volumeguard.VerifyCurrentMapping(os.Args[5]) != nil {
		reject()
	}
	if e = volumeguard.Prepare(os.Args[1], number(os.Args[3], false), number(os.Args[4], true)); e != nil {
		fmt.Fprintln(os.Stderr, "nixnetes volume guard: persistent volume preflight refused; data retained:", e)
		os.Exit(1)
	}
}

func reject() {
	fmt.Fprintln(os.Stderr, "nixnetes volume guard: invalid isolated invocation or mapping")
	os.Exit(1)
}
